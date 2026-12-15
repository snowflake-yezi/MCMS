#!/usr/bin/env python3
"""Live PG17 recovery drill. Requires Docker, Bash and a free MCMS_DRILL_PORT (default 54335)."""
import base64
from datetime import datetime, timedelta, timezone
import hashlib
import json
import os
from pathlib import Path
import secrets
import shutil
import stat
import subprocess
import tempfile
import time
import unittest

from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.hazmat.primitives.ciphers.aead import AESGCM


DEPLOY = Path(__file__).resolve().parent
NAME = os.environ.get('MCMS_DRILL_CONTAINER', 'mcms-pg-f2')
PG_PORT = f"127.0.0.1:{os.environ.get('MCMS_DRILL_PORT', '54335')}:5432"
SEED = """
INSERT INTO mcms_user(id,username,role,password_hash) VALUES ('admin','ops','domain_admin','test-hash');
INSERT INTO mcms_user_domain_grant VALUES ('admin','a.test');
INSERT INTO mcms_session(token_hash,auth_source,username,role,expires_at) VALUES
 (repeat('b',64),'db_user','ops','domain_admin',now()+interval '1 day'),
 (repeat('c',64),'mailbox','ops@a.test','member',now()+interval '1 day');
INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES
 ('a','a.test',true,'[]'), ('b','b.test',false,'[]');
INSERT INTO mcms_managed_mailbox(address,domain_id,account_id,quota_bytes,aliases) VALUES
 ('ops@a.test','a','acct1',1073741824,'[{"address":"alias@a.test","enabled":true}]'),
 ('help@b.test','b','acct2',2147483648,'[]'),('new@a.test','a','acct3',0,'[]');
INSERT INTO mcms_inbox_sync(mailbox_id) SELECT address FROM mcms_managed_mailbox;
INSERT INTO mcms_inbox_message(mailbox_id,email_id,message_id,subject,sender,recipients,
 received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch)
SELECT address,'e'||i,'<id'||i||'@example.test>','退款','user@example.test',address,
 now()-i*interval '1 hour','退款申请',i%2=1,i%3=0,i%4=0,
 ARRAY[(ARRAY['inbox','archive','junk','trash'])[i%4+1]],'退款申请',to_tsvector('simple','退 款 退款'),1
FROM mcms_managed_mailbox CROSS JOIN generate_series(1,12) i WHERE account_id<>'acct3';
UPDATE mcms_inbox_message SET unread=true WHERE email_id='e4';
INSERT INTO mcms_draft(id,owner_key,mailbox_id,mailbox_uid,subject,text_body)
 SELECT account_id,'admin',address,mailbox_uid,'draft','pending review' FROM mcms_managed_mailbox;
INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,to_addresses,subject,status,deliveries)
 SELECT account_id,address,mailbox_uid,address,'{user@example.test}','receipt','sent','[{"status":"sent"}]'
 FROM mcms_managed_mailbox;
INSERT INTO mcms_webhook_subscription(id,name,target_url,secret)
 VALUES ('hook','inbound','https://notify.test','HOOK_CIPHER');
INSERT INTO mcms_outbound_relay(id,name,host,password)
 VALUES ('relay','outbound','smtp.test','RELAY_CIPHER');
INSERT INTO mcms_api_key(id,name,key_prefix,key_hash,scopes,allowed_domains)
 VALUES ('key','reader','test',repeat('a',64),'{messages:read}','{a.test}');
"""


def docker(*args, sql=None):
    return subprocess.check_output(['docker', *args], input=sql, text=True).strip()


def encrypt(key, plaintext):
    nonce = os.urandom(12)
    sealed = nonce + AESGCM(key).encrypt(nonce, plaintext.encode(), None)
    return 'enc:v1:' + base64.b64encode(sealed).decode().rstrip('=')


def certificate(directory, expired=False):
    directory.mkdir(parents=True, exist_ok=True)
    key = ec.generate_private_key(ec.SECP256R1())
    name = x509.Name([x509.NameAttribute(x509.NameOID.COMMON_NAME, 'mx.a.test')])
    now = datetime.now(timezone.utc)
    cert = (x509.CertificateBuilder().subject_name(name).issuer_name(name).public_key(key.public_key())
            .serial_number(x509.random_serial_number()).not_valid_before(now - timedelta(days=2))
            .not_valid_after(now + timedelta(days=-1 if expired else 10)).sign(key, hashes.SHA256()))
    (directory / 'privkey.pem').write_bytes(key.private_bytes(serialization.Encoding.PEM,
        serialization.PrivateFormat.PKCS8, serialization.NoEncryption()))
    (directory / 'fullchain.pem').write_bytes(cert.public_bytes(serialization.Encoding.PEM))


class RecoveryDrill(unittest.TestCase):
    @classmethod
    def script(cls, name, *args, failure=None, env=None, warning=None):
        result = subprocess.run(['bash', DEPLOY / name, *args], capture_output=True, text=True, env=env)
        logs = result.stdout + result.stderr
        if any(value in logs for value in cls.private):
            raise AssertionError('Secret leaked in recovery output')
        if failure is None:
            if result.returncode:
                raise AssertionError(logs)
        elif not result.returncode or failure not in logs:
            raise AssertionError(f'Expected failure: {failure}; got {logs}')
        if warning and warning not in result.stderr:
            raise AssertionError(f'Missing warning: {warning}')
        return result.stdout.strip()

    @classmethod
    def setUpClass(cls):
        temp = tempfile.TemporaryDirectory(prefix='mcms-f2-')
        cls.addClassCleanup(temp.cleanup)
        cls.root = Path(temp.name)
        shared = cls.root / 'shared'
        certificate(shared / 'tls')
        (shared / 'tls/nested/private').mkdir(parents=True, mode=0o755)
        cls.private = [secrets.token_hex(32) for _ in range(8)]
        password, key, previous, receive, directory, tls, hook, relay = cls.private
        previous = base64.b64encode(bytes.fromhex(previous)).decode().rstrip('=')
        webhook = encrypt(base64.b64decode(previous + '='), hook)
        outbound = encrypt(bytes.fromhex(key), relay)
        cls.private.extend([previous, webhook, outbound, (shared / 'tls/privkey.pem').read_text().splitlines()[1]])
        cls.private.extend(['test-hash', 'a' * 64, 'legacy-hook', 'legacy-pass'])
        (shared / 'runtime.env').write_text(f'MCMS_IMAGE=caddy:2-alpine\nMCMS_DB_PASSWORD={password}\n'
                                          f'MCMS_SECRETS_KEY={key}\nMCMS_SECRETS_KEY_PREVIOUS={previous}\n')
        (shared / 'receive.json').write_text(json.dumps({'password': receive}))
        (shared / 'directory.json').write_text(json.dumps({
            'username': 'mcms-directory-0123456789abcdef01234567@a.test', 'password': directory}))
        (shared / 'tls/nested/private/test.key').write_text(tls)
        for volume in ('mail_config', 'mail_data'):
            path = cls.root / volume
            path.mkdir()
            (path / 'fixture').write_text('synthetic Stalwart data')

        pg = subprocess.check_output(['docker', 'create', '--name', NAME, '-p', PG_PORT,
                                      '-e', 'POSTGRES_USER=mcms', '-e', 'POSTGRES_PASSWORD', 'postgres:17-alpine'],
                                     text=True, env=dict(os.environ, POSTGRES_PASSWORD=password)).strip()
        try:
            docker('start', pg)
            for _ in range(60):
                if not subprocess.call(['docker', 'exec', pg, 'pg_isready', '-q', '-h', '127.0.0.1', '-U', 'mcms'],
                                       stderr=subprocess.DEVNULL):
                    break
                time.sleep(1)
            else:
                raise AssertionError('Source PostgreSQL startup timed out')
            psql = ('exec', '-i', pg, 'psql', '-XqAt', '-v', 'ON_ERROR_STOP=1', '-U', 'mcms')
            schemas = [DEPLOY.parent / 'internal' / package / 'schema.sql'
                       for package in ('auth', 'domain', 'inbox', 'integration', 'ops')]
            cls.schema = 'SET client_min_messages=warning;\n' + '\n'.join(p.read_text() for p in schemas)
            seed = SEED.replace('HOOK_CIPHER', webhook).replace('RELAY_CIPHER', outbound)
            docker(*psql, sql=cls.schema + seed)
            cls.tables = docker(*psql, sql="SELECT tablename FROM pg_tables WHERE schemaname='public' "
                                          "AND starts_with(tablename,'mcms_')").splitlines()
            stats = docker(*psql, sql='SELECT count(*),sum(total_count),sum(inbox_unread),sum(starred_count) '
                                      'FROM mcms_mailbox_stats')
            if stats != '2|24|2|8':
                raise AssertionError('Source trigger statistics are incorrect')
            args = ('--postgres-only', '--postgres-container', pg, '--shared-dir', shared,
                    '--output-dir', cls.root / 'backups')
            cls.good = Path(cls.script('backup-mcms.sh', *args))

            def rejected_snapshot(name, failure):
                cls.script('backup-mcms.sh', *args, failure=failure)
                if list(cls.good.parent.iterdir()) != [cls.good]:
                    raise AssertionError('Failed backup published or left partial files')
                # Simulate a checksum-valid archive from before the pre-seal audit.
                path = shutil.copytree(cls.good, cls.root / name)
                with (path / 'postgres.dump').open('wb') as out:
                    subprocess.run(['docker', 'exec', pg, 'pg_dump', '-Fc', '-U', 'mcms', 'mcms'],
                                   check=True, stdout=out)
                manifest = json.loads((path / 'manifest.json').read_text())
                del manifest['logical_verified']
                cls.rehash(path, manifest)
                return path

            docker(*psql, sql='UPDATE mcms_mailbox_stats SET archive_count=archive_count+1')
            cls.drift = rejected_snapshot('drift', 'mcms_mailbox_stats parity failed')
            docker(*psql, sql="UPDATE mcms_mailbox_stats SET archive_count=archive_count-1; "
                              "UPDATE mcms_sent_message SET mailbox_uid=''")
            cls.corrupt = rejected_snapshot('corrupt', 'Corrupt MCMS rows')
            cls.script('backup-mcms.sh', *args, '--allow-legacy', failure='Corrupt MCMS rows')
            docker(*psql, sql="ALTER TABLE mcms_sent_message DROP COLUMN mailbox_uid; DROP TABLE mcms_mailbox_stats; "
                              "UPDATE mcms_webhook_subscription SET secret='legacy-hook'; "
                              "UPDATE mcms_outbound_relay SET password='legacy-pass'")
            cls.script('backup-mcms.sh', *args, failure='--allow-legacy')
            old = cls.root / 'legacy.env'
            old.write_text(f'MCMS_IMAGE=caddy:2-alpine\nMCMS_DB_PASSWORD={password}\n')
            cls.legacy = Path(cls.script('backup-mcms.sh', *args, '--env-file', old, '--allow-legacy'))
        finally:
            docker('rm', '-fv', pg)

    def tearDown(self):
        self.assertEqual(docker('ps', '-aq', '--filter', f'name=^/{NAME}$'), '')

    def check_metadata(self, backup):
        for name in ('manifest.json', 'SHA256SUMS'):
            text = (backup / name).read_text()
            self.assertFalse(any(secret in text for secret in self.private), 'Secret leaked into backup metadata')

    def test_private_backup_inventory(self):
        self.check_metadata(self.good)
        self.assertEqual(stat.S_IMODE(self.good.stat().st_mode), 0o700)
        manifest = json.loads((self.good / 'manifest.json').read_text())
        self.assertTrue(manifest['postgres_version'].startswith('17.'))
        self.assertEqual(manifest['mcms_image'], 'caddy:2-alpine')
        self.assertEqual(manifest['schema_format'], 'current')
        self.assertIs(manifest['logical_verified'], True)
        self.assertEqual(manifest['table_counts']['mcms_session'], 2)
        self.assertCountEqual(self.tables, manifest['table_counts'])
        for table, count in {'inbox_message': 24, 'mailbox_stats': 2, 'managed_domain': 2, 'draft': 3,
                             'sent_message': 3, 'webhook_subscription': 1, 'outbound_relay': 1, 'api_key': 1}.items():
            self.assertEqual(manifest['table_counts']['mcms_' + table], count)
        for path in self.good.rglob('*'):
            if path.is_dir():
                self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o700)
            else:
                self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o600)
                if path.name not in ('manifest.json', 'SHA256SUMS'):
                    self.assertEqual(manifest['sha256'][path.relative_to(self.good).as_posix()],
                                     hashlib.sha256(path.read_bytes()).hexdigest())
        subprocess.run(['sha256sum', '--quiet', '-c', 'SHA256SUMS'], cwd=self.good, check=True)
        for source in (self.root / 'shared').rglob('*'):
            if source.is_file():
                self.assertEqual((self.good / source.relative_to(self.root / 'shared')).read_bytes(), source.read_bytes())

    def preflight_failure(self, path, *args, failure):
        fake = self.root / 'bin'
        fake.mkdir(exist_ok=True)
        marker = fake / 'called'
        (fake / 'docker').write_text('#!/bin/sh\ntouch "$MARKER"\nexit 99\n')
        (fake / 'docker').chmod(0o700)
        env = dict(os.environ, PATH=f"{fake}:{os.environ['PATH']}", MARKER=str(marker))
        self.script('restore-mcms.sh', *args, '--backup-dir', path, env=env, failure=failure)
        self.assertFalse(marker.exists())

    def test_checksum_and_apply_guards_before_docker(self):
        broken = shutil.copytree(self.good, self.root / 'tampered')
        with (broken / 'postgres.dump').open('ab') as f:
            f.write(b'bad')
        self.preflight_failure(broken, '--verify-isolated', failure='SHA-256')
        self.preflight_failure(broken, '--apply', '--confirm-destructive', failure='SHA-256')
        self.preflight_failure(self.good, '--apply', failure='--confirm-destructive')
        self.preflight_failure(self.good, '--apply', '--confirm-destructive', failure='PostgreSQL-only')
        self.preflight_failure(self.good, '--verify-isolated', '--min-sync-seq', '1', failure='requires --apply')
        for value in ('-1', '1.2', '9223372036854775807'):
            self.preflight_failure(self.good, '--apply', '--confirm-destructive', '--min-sync-seq', value,
                                   failure='Invalid --min-sync-seq')

    @staticmethod
    def rehash(path, manifest):
        hashes = {k: hashlib.sha256((path / k).read_bytes()).hexdigest() for k in manifest['sha256']}
        manifest['sha256'] = hashes.copy()
        (path / 'manifest.json').write_text(json.dumps(manifest))
        hashes['manifest.json'] = hashlib.sha256((path / 'manifest.json').read_bytes()).hexdigest()
        (path / 'SHA256SUMS').write_text(''.join(f'{hashes[k]}  {k}\n' for k in sorted(hashes)))

    def test_missing_key_even_with_valid_checksums(self):
        path = shutil.copytree(self.good, self.root / 'keyless')
        env = path / 'runtime.env'
        env.write_text(env.read_text().replace('MCMS_SECRETS_KEY=', 'DISABLED='))
        manifest = json.loads((path / 'manifest.json').read_text())
        manifest['sha256'][env.name] = hashlib.sha256(env.read_bytes()).hexdigest()
        self.rehash(path, manifest)
        self.preflight_failure(path, '--verify-isolated', failure='MCMS_SECRETS_KEY')

    def test_count_mismatch(self):
        path = shutil.copytree(self.good, self.root / 'wrong-count')
        manifest = json.loads((path / 'manifest.json').read_text())
        manifest['table_counts']['mcms_api_key'] += 1
        self.rehash(path, manifest)
        self.script('restore-mcms.sh', '--verify-isolated', path, failure='row count mismatch')

    def test_legacy_checkpoint(self):
        self.check_metadata(self.legacy)
        self.assertEqual(json.loads((self.legacy / 'manifest.json').read_text())['schema_format'], 'legacy')
        self.assertIs(json.loads((self.legacy / 'manifest.json').read_text())['logical_verified'], False)
        self.preflight_failure(self.legacy, '--verify-isolated', failure='--allow-legacy')
        result = self.script('restore-mcms.sh', '--allow-legacy', '--verify-isolated', self.legacy)
        self.assertIn('Verified legacy checkpoint', result)
        self.script('restore-mcms.sh', '--allow-legacy', '--verify-isolated', self.corrupt, failure='Corrupt MCMS rows')

    def changed_key(self, source, name, setting, value):
        path = shutil.copytree(source, self.root / name)
        env = path / 'runtime.env'
        env.write_text(''.join(f'{setting}={value}\n' if line.startswith(setting + '=') else line
                               for line in env.read_text().splitlines(keepends=True)))
        self.rehash(path, json.loads((path / 'manifest.json').read_text()))
        return path

    def test_bad_runtime_values(self):
        for i, (key, value, message) in enumerate([
                ('MCMS_SECRETS_KEY', '${PRIMARY}', 'Unresolved variable'),
                ('MCMS_DB_PASSWORD', '${DB_PASSWORD}', 'Unresolved variable'),
                ('MCMS_SECRETS_KEY', 'invalid', 'Invalid MCMS_SECRETS_KEY'),
                ('MCMS_SECRETS_KEY_PREVIOUS', 'bad', 'Invalid MCMS_SECRETS_KEY_PREVIOUS'),
                ('MCMS_SECRETS_KEY_PREVIOUS', self.private[1] + ',', 'Invalid MCMS_SECRETS_KEY_PREVIOUS')]):
            path = self.changed_key(self.good, f'bad-env-{i}', key, value)
            self.preflight_failure(path, '--verify-isolated', failure=message)

    def test_wrong_relay_and_webhook_keys(self):
        for setting in ('MCMS_SECRETS_KEY', 'MCMS_SECRETS_KEY_PREVIOUS'):
            path = self.changed_key(self.good, setting, setting, secrets.token_hex(32))
            self.script('restore-mcms.sh', '--verify-isolated', path, failure='Cannot decrypt')

    def test_statistics_drift(self):
        self.script('restore-mcms.sh', '--verify-isolated', self.drift, failure='parity failed')

    def test_unverified_backups_do_not_displace_verified_floor(self):
        base = self.root / 'floor'
        base.mkdir()
        for i, flag in enumerate((True, True, True, True, None, False, 1, 'true')):
            path = shutil.copytree(self.good, base / f'mcms-postgres-2025010{i+1}T000000Z-abcdefgh')
            manifest = json.loads((path / 'manifest.json').read_text())
            if flag is None:
                del manifest['logical_verified']
            else:
                manifest['logical_verified'] = flag
            self.rehash(path, manifest)
            os.utime(path, (1, 1))
        subprocess.run(['python3', '-B', DEPLOY / 'recovery-files.py', 'prune', base, 'postgres', '14'],
                       capture_output=True, check=True)
        self.assertCountEqual([p.name for p in base.iterdir()],
                              [f'mcms-postgres-2025010{i}T000000Z-abcdefgh' for i in range(2, 9)])

    def test_retention_preserves_latest_three_per_mode(self):
        base = self.root / 'retention'
        base.mkdir()
        for mode in ('full', 'postgres'):
            for i in range(1, 6):
                path = shutil.copytree(self.good, base / f'mcms-{mode}-2025010{i}T000000Z-abcdefgh')
                os.utime(path, (1, 1))
        for i, artifact in [(0, 'tls/nested/unlisted'), (6, 'manifest.json'), (7, 'postgres.dump'),
                            (8, 'SHA256SUMS'), (9, 'unlisted')]:
            path = shutil.copytree(self.good, base / f'mcms-postgres-2025010{i}T000000Z-abcdefgh')
            (path / artifact).write_text('invalid')
            os.utime(path, (1, 1))
        result = subprocess.run(['python3', '-B', DEPLOY / 'recovery-files.py', 'prune', base, 'postgres', '14'],
                                capture_output=True, text=True, check=True)
        self.assertEqual(result.stderr.count('WARNING'), 5)
        subprocess.run(['python3', '-B', DEPLOY / 'recovery-files.py', 'prune', base, 'full', '14'],
                       capture_output=True, check=True)  # wrong mode in otherwise valid manifests
        self.assertEqual(len(list(base.glob('mcms-full-*'))), 5)
        self.assertCountEqual([p.name for p in base.glob('mcms-postgres-*')],
                              [f'mcms-postgres-2025010{i}T000000Z-abcdefgh' for i in [0, *range(3, 10)]])

    def test_corrupt_live_receipt(self):
        self.script('restore-mcms.sh', '--verify-isolated', self.corrupt, failure='Corrupt MCMS rows')

    def test_fresh_isolated_restore(self):
        result = self.script('restore-mcms.sh', '--verify-isolated', self.good)
        self.assertIn(f'Verified {len(self.tables)} tables; mcms_mailbox_stats parity OK; corrupt rows: 0', result)

    def test_expired_tls_drill_warns(self):
        path = shutil.copytree(self.good, self.root / 'expired-pg')
        certificate(path / 'tls', expired=True)
        self.rehash(path, json.loads((path / 'manifest.json').read_text()))
        self.script('restore-mcms.sh', '--verify-isolated', path, warning='Invalid or expired TLS')

    def synthetic_project(self):
        # A random project owns all volumes. Never pass the production file to Compose.
        project = 'dr-f2-' + secrets.token_hex(6)
        shared = shutil.copytree(self.root / 'shared', self.root / project)
        compose = self.root / f'{project}.json'
        tls = f'{shared}/tls:/run/mcms-tls:ro'
        stub = {'image': 'caddy:2-alpine', 'entrypoint': ['sh', '-ec'], 'command': [
            'mkdir -p /srv/api/v1; echo ok > /srv/api/v1/status; exec caddy file-server --root /srv --listen :8080']}
        compose.write_text(json.dumps({
            'services': {
                'postgres': {'image': 'postgres:17-alpine', 'container_name': NAME,
                             'ports': [PG_PORT], 'volumes': ['pgdata:/var/lib/postgresql/data'],
                             'environment': {'POSTGRES_PASSWORD': '${MCMS_DB_PASSWORD}', 'POSTGRES_USER': 'mcms'},
                             'healthcheck': {'test': ['CMD', 'pg_isready', '-h', '127.0.0.1', '-U', 'mcms'],
                                             'interval': '1s', 'retries': 60}},
                'mcms': dict(stub, ports=['127.0.0.1:18082:8080'], environment={
                    'PGHOST': 'postgres', 'PGDATABASE': 'mcms', 'PGUSER': 'mcms',
                    'PGPASSWORD': '${MCMS_DB_PASSWORD}', 'MCMS_SECRETS_KEY': '${MCMS_SECRETS_KEY}',
                    'MCMS_SECRETS_KEY_PREVIOUS': '${MCMS_SECRETS_KEY_PREVIOUS}'}, volumes=[
                    f'{shared}/{name}:/run/config/{name}:ro' for name in ('directory.json', 'receive.json')]),
                'caddy': dict(stub, volumes=[tls]),
                'stalwart': dict(stub, volumes=['mail_config:/etc/stalwart', 'mail_data:/var/lib/stalwart', tls])},
            'volumes': {'pgdata': {}, 'mail_config': {}, 'mail_data': {}}}))
        dc = ('compose', '-p', project, '--env-file', str(shared / 'runtime.env'), '-f', str(compose))
        args = ('--project-name', project, '--compose-file', compose, '--shared-dir', shared)
        return shared, compose, dc, args

    @unittest.skipUnless(hasattr(os, 'geteuid') and os.geteuid() == 0, 'Full backup requires root-owned files')
    def test_full_backup_requires_archived_web_host(self):
        shared, compose, dc, args = self.synthetic_project()
        model = json.loads(compose.read_text())
        model['services']['caddy']['environment'] = {'MCMS_WEB_HOST': '${MCMS_WEB_HOST:?required}'}
        compose.write_text(json.dumps(model))
        runtime = shared / 'runtime.env'
        original = runtime.read_text()
        host = 'web.a.test'
        runtime.write_text(original + f'MCMS_WEB_HOST={host}\n')
        output = self.root / 'missing-host'
        try:
            docker(*dc, 'up', '-d', '--wait', 'postgres')
            for assignment in ('', 'MCMS_WEB_HOST=\n', 'MCMS_WEB_HOST="  "\n'):
                with self.subTest(assignment=assignment):
                    runtime.write_text(original + assignment)
                    self.script('backup-mcms.sh', *args, '--output-dir', output,
                                env=dict(os.environ, MCMS_WEB_HOST=host), failure='Missing MCMS_WEB_HOST')
                    self.assertFalse(list(output.iterdir()))
        finally:
            runtime.write_text(original + f'MCMS_WEB_HOST={host}\n')
            docker(*dc, 'down', '-v')

    @unittest.skipUnless(hasattr(os, 'geteuid') and os.geteuid() == 0, 'Full apply requires root for chown')
    def test_empty_backup_cursor_and_absent_optional_files(self):
        shared, _, dc, args = self.synthetic_project()
        psql = ('exec', '-i', NAME, 'psql', '-XqAt', '-v', 'ON_ERROR_STOP=1', '-U', 'mcms')
        try:
            docker(*dc, 'up', '-d', '--wait')
            docker(*psql, sql=self.schema)
            self.assertEqual(docker(*psql, sql='SELECT last_value,is_called FROM mcms_inbox_message_sync_seq_seq'),
                             '1|f')
            mail = docker(*dc, 'ps', '-q', 'stalwart')
            for dest in ('/etc/stalwart', '/var/lib/stalwart'):
                docker('exec', mail, 'touch', dest + '/fixture')
            backup = Path(self.script('backup-mcms.sh', *args, '--output-dir', self.root / 'backups'))
            manifest = json.loads((backup / 'manifest.json').read_text())
            self.assertEqual(manifest['table_counts']['mcms_inbox_message'], 0)
            optional = ('smtp-pause.json', 'stalwart-admin.json', 'web-login.txt')
            for name in optional:
                self.assertNotIn(name, manifest['sha256'])
                (shared / name).write_text('stale')
            (shared / 'unrelated').write_text('keep')
            result = self.script('restore-mcms.sh', '--apply', '--confirm-destructive', backup, *args,
                                 '--min-sync-seq', '1')
            self.assertIn('pre-restore=0 snapshot=0 minimum=1 post-restore=1001', result)
            seq = docker(*psql, sql="""
                INSERT INTO mcms_inbox_sync(mailbox_id) VALUES ('ops@a.test');
                INSERT INTO mcms_inbox_message(mailbox_id,email_id,subject,sender,recipients,received_at,
                    snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch)
                VALUES ('ops@a.test','first','','','',now(),'',true,false,false,'{inbox}','','',1);
                SELECT sync_seq FROM mcms_inbox_message WHERE sync_seq > 1;
            """)
            self.assertGreater(int(seq), 1)
            for name in optional:
                self.assertFalse((shared / name).exists())
            self.assertEqual((shared / 'unrelated').read_text(), 'keep')
        finally:
            docker(*dc, 'down', '-v')

    @unittest.skipUnless(hasattr(os, 'geteuid') and os.geteuid() == 0, 'Full apply requires root for chown')
    def test_full_synthetic_apply(self):
        shared, compose, dc, args = self.synthetic_project()
        (shared / 'smtp-pause.json').write_text(json.dumps({
            'username': 'mcms_rcpt_0123456789abcdef', 'password': self.private[4]}))
        try:
            bad_stop = json.loads(compose.read_text())
            bad_stop['services']['stalwart']['command'] = ["trap 'exit 1' TERM; while :; do sleep 1; done"]
            abnormal = self.root / 'abnormal.json'
            abnormal.write_text(json.dumps(bad_stop))
            docker(*dc[:-1], str(abnormal), 'up', '-d', '--wait')
            self.script('backup-mcms.sh', *args, '--compose-file', abnormal, '--output-dir', self.root / 'failed',
                        failure='Unclean stalwart shutdown (exited:1)')
            self.assertFalse(list((self.root / 'failed').iterdir()))
            for service in ('mcms', 'stalwart'):
                self.assertTrue(docker(*dc, 'ps', '-q', service))
            docker(*dc, 'up', '-d', '--wait')
            pg = docker(*dc, 'ps', '-q', 'postgres')
            with (self.good / 'postgres.dump').open('rb') as dump:
                subprocess.run(['docker', 'exec', '-i', pg, 'pg_restore', '-e', '-U', 'mcms', '-d', 'mcms'],
                               stdin=dump, check=True)
            mail = docker(*dc, 'ps', '-q', 'stalwart')
            for volume, dest in [('mail_config', '/etc/stalwart'), ('mail_data', '/var/lib/stalwart')]:
                docker('cp', str(self.root / volume / 'fixture'), mail + ':' + dest + '/fixture')
            full = Path(self.script('backup-mcms.sh', *args, '--output-dir', self.root / 'backups'))
            self.check_metadata(full)
            manifest = json.loads((full / 'manifest.json').read_text())
            self.assertIs(manifest['logical_verified'], True)
            self.assertEqual(manifest['table_counts']['mcms_session'], 2)
            self.assertTrue(manifest['network_cidrs'])
            apply = ('--apply', '--confirm-destructive')
            wrong = self.changed_key(full, 'wrong-full', 'MCMS_SECRETS_KEY', secrets.token_hex(32))
            self.preflight_failure(wrong, *apply, *args, failure='Cannot decrypt')
            for name in ('pgdata', 'mail_config', 'mail_data', 'key'):
                model = json.loads(compose.read_text())
                if name == 'key':
                    model['services']['mcms']['environment']['MCMS_SECRETS_KEY'] = secrets.token_hex(32)
                    failure = 'Compose MCMS_SECRETS_KEY'
                else:
                    model['volumes'][name]['name'] = 'not-our-volume'
                    failure = 'volume definition'
                bad = self.root / 'bad-compose.json'
                bad.write_text(json.dumps(model))
                self.script('restore-mcms.sh', *apply, full, *args, '--compose-file', bad, failure=failure)
            conflict = docker('run', '-d', '--network', 'none', '-v', f'{shared}:/conflict:ro',
                              '--entrypoint', 'sleep', 'caddy:2-alpine', '300')
            try:
                self.script('restore-mcms.sh', *apply, full, *args, failure='in use by another project')
            finally:
                docker('rm', '-fv', conflict)
            expired = shutil.copytree(full, self.root / 'expired-full')
            certificate(expired / 'tls', expired=True)
            manifest['network_cidrs'] = ['192.0.2.0/24']
            self.rehash(expired, manifest)
            self.preflight_failure(expired, *apply, *args, failure='Invalid or expired TLS')
            replacement = self.root / 'replacement'
            certificate(replacement)
            shutil.copyfile(shared / 'tls/privkey.pem', replacement / 'privkey.pem')
            self.preflight_failure(expired, *apply, *args, '--tls-dir', replacement, failure='replacement TLS')
            certificate(replacement)
            self.assertEqual(docker(*dc, 'ps', '-q', 'stalwart'), mail)
            self.assertEqual(docker(*dc, 'ps', '-q', 'postgres'), pg)
            docker('exec', mail, 'sh', '-ec', 'rm /etc/stalwart/fixture; touch /var/lib/stalwart/.stale')
            docker('exec', pg, 'psql', '-U', 'mcms', '-c', 'DELETE FROM mcms_api_key; DELETE FROM mcms_session; '
                   "SELECT setval(pg_get_serial_sequence('mcms_inbox_message','sync_seq'),12000,true)")
            (shared / 'receive.json').write_text('{}')
            # Exercise the second key check, inside the unswitched database.
            checks = wrong / 'credential-checks.json'
            checks.write_text('[]')
            self.rehash(wrong, json.loads((wrong / 'manifest.json').read_text()))
            self.script('restore-mcms.sh', *apply, wrong, *args, failure='Cannot decrypt')
            pg = docker(*dc, 'ps', '-q', 'postgres')
            self.assertEqual(docker('exec', pg, 'psql', '-U', 'mcms', '-Atc',
                                     "SELECT count(*) FROM pg_database WHERE starts_with(datname,'mcms_restoring_')"), '0')
            self.assertEqual((shared / 'receive.json').read_text(), '{}')
            self.assertEqual(docker('exec', pg, 'psql', '-U', 'mcms', '-Atc',
                                    'SELECT count(*) FROM mcms_api_key'), '0')
            result = self.script('restore-mcms.sh', *apply, full, *args, '--min-sync-seq', '11000',
                                 warning='SECURITY WARNING')
            self.assertIn('Restore healthy', result)
            self.assertIn('pre-restore=12000 snapshot=24 minimum=11000 post-restore=13000', result)
            pg = docker(*dc, 'ps', '-q', 'postgres')
            check = "SELECT count(*),pg_sequence_last_value(pg_get_serial_sequence('mcms_inbox_message'," \
                    "'sync_seq')::regclass) FROM mcms_session"
            self.assertEqual(docker('exec', pg, 'psql', '-U', 'mcms', '-Atc', check), '0|13000')
            self.assertEqual(docker('exec', pg, 'psql', '-U', 'mcms', '-Atc',
                                    'SELECT count(*) FROM mcms_api_key'), '1')
            mail = docker(*dc, 'ps', '-q', 'stalwart')
            docker('exec', mail, 'sh', '-ec', 'test -s /etc/stalwart/fixture; test -s /var/lib/stalwart/fixture; '
                                             'test ! -e /var/lib/stalwart/.stale')
            for name in ('runtime.env', 'directory.json', 'receive.json', 'tls/privkey.pem'):
                path = shared / name
                self.assertEqual(stat.S_IMODE(path.stat().st_mode), {'.json': 0o400, '.pem': 0o640, '.env': 0o600}[path.suffix])
                self.assertEqual(path.stat().st_uid, 65532 if name.endswith('.json') else 0)
                self.assertEqual(path.stat().st_gid, {'.json': 65532, '.pem': 2000, '.env': 0}[path.suffix])
                self.assertTrue(path.read_bytes() == (self.root / 'shared' / name).read_bytes())
            docker(*dc, 'down', '-v')
            sums = (expired / 'SHA256SUMS').read_bytes()
            result = self.script('restore-mcms.sh', *apply, expired, *args, '--tls-dir', replacement,
                                 '--min-sync-seq', '15000', warning='CIDRs changed')
            self.assertIn('pre-restore=0 snapshot=24 minimum=15000 post-restore=16000', result)
            self.assertEqual(docker('exec', NAME, 'psql', '-U', 'mcms', '-Atc', check), '0|16000')
            for name in ('fullchain.pem', 'privkey.pem'):
                self.assertTrue((replacement / name).read_bytes() == (shared / 'tls' / name).read_bytes())
            self.assertEqual(sums, (expired / 'SHA256SUMS').read_bytes())
            subprocess.run(['sha256sum', '--quiet', '-c', 'SHA256SUMS'], cwd=expired, check=True)
        finally:
            docker(*dc, 'down', '-v')


if __name__ == '__main__':
    unittest.main(verbosity=2)
