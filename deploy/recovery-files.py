"""Private backup inventory, preflight and retention. Never source runtime.env."""
from datetime import datetime
import hashlib
from ipaddress import ip_network
import json
import os
from pathlib import Path
import re
import shutil
import ssl
import subprocess
import sys
import tarfile
import time

from recovery_compose import check_layout, directory_check, network
from recovery_credentials import authenticate, require, settings

CONFIG = {'receive.json', 'directory.json'}
ADMIN = {'smtp-pause.json', 'stalwart-admin.json', 'web-login.txt'}
VOLUMES = {'mail_config.tar.gz', 'mail_data.tar.gz'}
TLS = {'tls/privkey.pem', 'tls/fullchain.pem'}
BASE = {'postgres.dump', 'schema.sql', 'runtime.env'}
FULL = CONFIG | TLS | VOLUMES | {'credential-checks.json'}


def valid_tls(directory):
    def openssl(*args):
        return subprocess.check_output(['openssl', *args], stdin=subprocess.DEVNULL,
                                       stderr=subprocess.DEVNULL, text=True)

    cert, key = directory / 'fullchain.pem', directory / 'privkey.pem'
    if directory.is_symlink() or any(p.is_symlink() or not p.is_file() for p in (cert, key)):
        return False
    try:
        dates = openssl('x509', '-inform', 'PEM', '-in', cert, '-noout', '-dates')
        start, end = (ssl.cert_time_to_seconds(line.split('=', 1)[1]) for line in dates.splitlines())
        openssl('pkey', '-inform', 'PEM', '-in', key, '-passin', 'pass:', '-noout', '-check')
        return (start <= time.time() < end and
                openssl('x509', '-in', cert, '-noout', '-pubkey') ==
                openssl('pkey', '-in', key, '-passin', 'pass:', '-pubout'))
    except (ValueError, subprocess.CalledProcessError):
        return False


def restore_admin(root, shared):
    inventory = json.loads((root / 'manifest.json').read_text())['sha256']
    for name in ADMIN:
        target = Path(shared) / name
        if name in inventory:
            subprocess.run(['install', '-T', '-m', '0600', root / name, target], check=True)
        else:
            target.unlink(missing_ok=True)


def collect(root, shared, env, mode, policy):
    shutil.copyfile(env, root / 'runtime.env')
    settings(root / 'runtime.env', policy == 'allow-legacy')
    for name in CONFIG | ADMIN:
        source = Path(shared) / name
        if source.exists() or (mode == 'full' and name in CONFIG):
            require(not source.is_symlink(), 'Unexpected configuration link')
            shutil.copyfile(source, root / name)
    tls = Path(shared) / 'tls'
    if tls.exists() or mode == 'full':
        require(not tls.is_symlink(), 'Unexpected TLS link')
        shutil.copytree(tls, root / 'tls', symlinks=True, copy_function=shutil.copyfile)
        (root / 'tls').chmod(0o700)


def walk(root):
    # Unlike rglob, fail closed on unreadable directories, including during pruning.
    for path in sorted(root.iterdir()):
        require(not path.is_symlink() and not os.path.ismount(path), 'Unsafe artifact path')
        yield path
        if path.is_dir():
            yield from walk(path)


def inventory(root, normalize=False):
    require(not root.is_symlink() and root.is_dir(), 'Unsafe backup directory')
    hashes = {}
    directories = []
    for path in walk(root):
        name = path.relative_to(root).as_posix()
        require(re.fullmatch(r'[\w./-]+', name), 'Unsafe artifact path')
        if path.is_dir():
            require(name == 'tls' or name.startswith('tls/'), 'Unexpected directory')
            directories.append(name)
            if normalize:
                path.chmod(0o700)
            continue
        require(path.is_file(), 'Not a regular artifact')
        if normalize:
            path.chmod(0o600)
        if name != 'SHA256SUMS':
            hashes[name] = digest(path)
    return hashes, directories


def digest(path):
    sha = hashlib.sha256()
    with path.open('rb') as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b''):
            sha.update(chunk)
    return sha.hexdigest()


def sums(hashes):
    return ''.join(f'{hashes[name]}  {name}\n' for name in sorted(hashes))


def validate(root, manifest, hashes):
    mode = manifest['mode']
    require(manifest['format'] == 1 and mode in ('full', 'postgres'), 'Unknown backup format')
    require(datetime.fromisoformat(manifest['timestamp']).tzinfo and manifest['postgres_version'].startswith('17.'),
            'Invalid timestamp or PostgreSQL version')
    counts = manifest['table_counts']
    require(manifest['schema_format'] in ('current', 'legacy'), 'Invalid schema format')
    legacy = manifest['schema_format'] == 'legacy'
    tables = {'mcms_inbox_message', 'mcms_managed_mailbox'}
    if not legacy:
        tables.update({'mcms_mailbox_stats', 'mcms_draft', 'mcms_sent_message', 'mcms_idempotency',
                       'mcms_webhook_subscription'})
        require({'mcms_outbound_relay', 'mcms_smtp_relay'} & counts.keys(), 'Missing relay table')
    require(tables <= counts.keys()
            and all(k.startswith('mcms_') and type(v) is int and v >= 0 for k, v in counts.items()),
            'Invalid table inventory')
    required = BASE | FULL if mode == 'full' else BASE
    require(required <= hashes.keys() and all((root / name).stat().st_size for name in required),
            'Missing required artifact')
    require(all(name in required | CONFIG | ADMIN or name.startswith('tls/') for name in hashes),
            'Unexpected artifact')
    values, keys = settings(root / 'runtime.env', legacy)
    require(values['MCMS_IMAGE'] == manifest['mcms_image'], 'MCMS image mismatch')
    if mode == 'full':
        cidrs = manifest['network_cidrs']
        require(isinstance(cidrs, list) and cidrs and all(str(ip_network(c)) == c for c in cidrs),
                'Invalid source network CIDRs')
        checks = json.loads((root / 'credential-checks.json').read_text())
        require(isinstance(checks, list), 'Invalid credential checks')
        authenticate(checks, keys)
    with (root / 'postgres.dump').open('rb') as dump:
        require(dump.read(5) == b'PGDMP', 'Not a custom-format dump')
    schema = (root / 'schema.sql').read_text()
    require('CREATE TABLE public.mcms_inbox_message' in schema, 'Schema sanity check failed')
    if mode == 'full' and 'mcms_rcpt_policy.paused' in schema:
        require('smtp-pause.json' in hashes, 'Missing SMTP policy credentials')
    for name in hashes.keys() & (CONFIG | {'smtp-pause.json', 'stalwart-admin.json'}):
        config = json.loads((root / name).read_text())
        if name == 'directory.json':
            require(config.get('username') and config.get('password'), 'Invalid directory credentials')
    for name in hashes.keys() & VOLUMES:
        with tarfile.open(root / name, 'r|gz') as archive:
            files = 0
            for item in archive:
                path = Path(item.name)
                require(not path.is_absolute() and '..' not in path.parts and (item.isfile() or item.isdir()),
                        'Unsafe volume member')
                files += item.isfile()
            require(files, 'Empty volume')


def seal(root, mode, timestamp):
    info = root / '.snapshot'
    manifest = json.loads(info.read_text())
    require(manifest['schema_format'] == 'legacy' or manifest.get('logical_verified') is True,
            'Refusing to seal an unverified current backup')
    info.unlink()
    if mode == 'full':
        networks = root / '.networks'
        manifest['network_cidrs'] = json.loads(networks.read_text())
        networks.unlink()
    root.chmod(0o700)
    hashes, directories = inventory(root, normalize=True)
    values, _ = settings(root / 'runtime.env', manifest['schema_format'] == 'legacy')
    manifest.update(format=1, mode=mode, timestamp=timestamp, mcms_image=values['MCMS_IMAGE'],
                    sha256=hashes.copy(), directories=directories)
    validate(root, manifest, hashes)
    path = root / 'manifest.json'
    path.write_text(json.dumps(manifest, indent=2, sort_keys=True) + '\n')
    hashes[path.name] = digest(path)
    (root / 'SHA256SUMS').write_text(sums(hashes))
    path.chmod(0o600)
    (root / 'SHA256SUMS').chmod(0o600)


def verify(root, action, policy='current', tls_dir=''):
    # Generate the complete inventory ourselves. A truncated checksum list or
    # a path outside the backup must never be accepted by sha256sum -c.
    hashes, directories = inventory(root)
    require(sums(hashes) == (root / 'SHA256SUMS').read_text(), 'SHA-256 checksum mismatch')
    hashes.pop('manifest.json')
    manifest = json.loads((root / 'manifest.json').read_text())
    require(hashes == manifest['sha256'], 'Manifest SHA-256 mismatch')
    require(directories == manifest['directories'], 'Unexpected backup directories')
    validate(root, manifest, hashes)
    require(manifest['schema_format'] == 'current' or policy == 'allow-legacy',
            'Legacy checkpoint requires --allow-legacy')
    require(action != 'apply' or manifest['mode'] == 'full', 'Cannot apply a PostgreSQL-only backup')
    if action != 'prune' and ('tls' in directories or tls_dir):
        archived = valid_tls(root / 'tls')
        if tls_dir:
            require(valid_tls(Path(tls_dir)), 'Invalid or expired replacement TLS certificate/key')
        elif not archived:
            message = 'Invalid or expired TLS certificate/key; supply --tls-dir on apply'
            require(action != 'apply', message)
            print('WARNING: ' + message, file=sys.stderr)
    return manifest


def prune(root, mode, days):
    pattern = re.compile(rf'mcms-{mode}-\d{{8}}T\d{{6}}Z-[a-zA-Z0-9]{{8}}')
    cutoff = time.time() - int(days) * 86400
    verified = 0
    for path in sorted(root.iterdir(), reverse=True):
        if not pattern.fullmatch(path.name):
            continue
        try:
            require(not path.is_mount(), 'Backup is a mount point')
            manifest = verify(path, 'prune', 'allow-legacy')
            require(manifest['mode'] == mode, 'Wrong backup mode')
            require(manifest['schema_format'] == 'current' and manifest.get('logical_verified') is True,
                    'Missing logical verification')
        except (Exception, SystemExit):
            print(f'WARNING: skipping unverified backup {path.name}', file=sys.stderr)
            continue
        verified += 1
        if verified <= 3:
            continue
        if path.stat().st_mtime >= cutoff:
            continue
        # Tar validation may have taken minutes. Never recursively remove an
        # entry that appeared after the inventory was taken.
        files = set(manifest['sha256']) | {'manifest.json', 'SHA256SUMS'}
        if {p.relative_to(path).as_posix() for p in walk(path)} != files | set(manifest['directories']):
            print(f'WARNING: skipping changed backup {path.name}', file=sys.stderr)
            continue
        for name in files:
            (path / name).unlink()
        for name in reversed(manifest['directories']):
            (path / name).rmdir()
        path.rmdir()


if __name__ == '__main__':
    command, directory, *args = sys.argv[1:]
    try:
        {'collect': collect, 'seal': seal, 'verify': verify, 'prune': prune, 'restore-admin': restore_admin,
         'layout': check_layout, 'network': network, 'directory': directory_check}[command](Path(directory), *args)
    except Exception:
        # Parsing errors may include credentials or mail content.
        sys.exit(f'Backup {command} failed: invalid or inaccessible artifacts')
