#!/usr/bin/env python3
import argparse
import base64
import http.client
import json
import os
from pathlib import Path
import re
import shlex
import socket
import ssl
import stat
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlsplit


class SetupError(Exception):
    pass


def deployment_host(key, override, shared_dir):
    value = override or os.environ.get(key)
    if not value:
        path = shared_dir / 'runtime.env'
        if path.is_file():
            for line in path.read_text(encoding='utf-8').splitlines():
                name, delimiter, raw = line.partition('=')
                if delimiter and name.strip() in (key, 'export ' + key):
                    words = shlex.split(raw, comments=True)
                    value = words[0] if len(words) == 1 else ''
    hostname = (value or '').strip().rstrip('.').lower()
    label = r'[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?'
    if len(hostname) > 253 or not re.fullmatch(label + r'(?:\.' + label + r')+', hostname):
        raise SetupError(f'Set {key} to a fully qualified hostname in runtime.env, the environment or on the command line')
    return hostname


class LocalTLS(http.client.HTTPConnection):
    def connect(self):
        connection = socket.create_connection(('127.0.0.1', self.port), timeout=self.timeout)
        try:
            self.sock = ssl.create_default_context().wrap_socket(connection, server_hostname=self.host)
        except Exception:
            connection.close()
            raise


class Jmap:
    def __init__(self, hostname, credentials, tls=False):
        self.hostname = hostname
        self.tls = tls
        value = base64.b64encode(credentials.encode()).decode('ascii')
        self.headers = {'Authorization': 'Basic ' + value, 'Host': hostname, 'Content-Type': 'application/json'}

    def request(self, method, path, body=None):
        if self.tls:
            connection = LocalTLS(self.hostname, 18443, timeout=12)
        else:
            connection = http.client.HTTPConnection('127.0.0.1', 18081, timeout=12)
        try:
            connection.request(method, path, body, self.headers)
            response = connection.getresponse()
            if response.status != 200:
                raise SetupError(f'{path} returned HTTP {response.status}')
            return json.loads(response.read())
        finally:
            connection.close()

    def call(self, method, arguments):
        payload = {'using': ['urn:ietf:params:jmap:core', 'urn:stalwart:jmap'],
                   'methodCalls': [[method, arguments, '0']]}
        response = self.request('POST', '/jmap/', json.dumps(payload))
        name, result, tag = response['methodResponses'][0]
        if tag != '0' or name != method or result.get('notCreated') or result.get('notUpdated'):
            raise SetupError(f'Stalwart rejected {method}')
        return result


def require_private(path):
    info = path.lstat()
    if not stat.S_ISREG(info.st_mode) or info.st_mode & 0o077:
        raise SetupError(f'{path} must be a regular owner-only file (0400 or 0600)')


def install_private(path, text, replace=False):
    with tempfile.NamedTemporaryFile(dir=path.parent, mode='w', encoding='utf-8', delete=False) as handle:
        temporary = Path(handle.name)
        try:
            os.fchmod(handle.fileno(), 0o600)
            handle.write(text)
            handle.flush()
            os.fsync(handle.fileno())
            if replace:
                os.replace(temporary, path)
            else:
                os.link(temporary, path)
            directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
            try:
                os.fsync(directory)
            finally:
                os.close(directory)
        finally:
            temporary.unlink(missing_ok=True)


def check_tls_files(root):
    chain = root / 'tls/fullchain.pem'
    key = root / 'tls/privkey.pem'
    permissions = key.stat()
    owner_can_read = permissions.st_uid == 2000 and permissions.st_mode & stat.S_IRUSR
    group_can_read = permissions.st_gid == 2000 and permissions.st_mode & stat.S_IRGRP
    if not stat.S_ISREG(permissions.st_mode) or permissions.st_mode & 0o037 or not (owner_can_read or group_can_read):
        raise SetupError(f'{key} must be readable by Stalwart UID/GID 2000 (deployed mode root:2000 0640)')
    ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER).load_cert_chain(chain, key, password=b'')


def provision_cert(client):
    chain = {'@type': 'File', 'filePath': '/run/mcms-tls/fullchain.pem'}
    key = {'@type': 'File', 'filePath': '/run/mcms-tls/privkey.pem'}
    certs = client.call('x:Certificate/get', {'properties': ['id', 'certificate', 'privateKey']})['list']
    selected = next((item for item in certs if (item.get('certificate') or {}).get('filePath') == chain['filePath']), None)
    if selected is None:
        created = client.call('x:Certificate/set', {'create': {'mx': {'certificate': chain, 'privateKey': key}}})
        cert_id = created['created']['mx']['id']
    else:
        cert_id = selected['id']
        if (selected.get('privateKey') or {}).get('filePath') != key['filePath']:
            client.call('x:Certificate/set', {'update': {cert_id: {'privateKey': key}}})
    settings = get_settings(client)
    if settings.get('defaultCertificateId') != cert_id:
        client.call('x:SystemSettings/set', {'update': {'singleton': {'defaultCertificateId': cert_id}}})


def get_settings(client):
    return client.call('x:SystemSettings/get', {'ids': ['singleton'], 'properties': ['id', 'defaultCertificateId']})['list'][0]


def wait_for_stalwart_http(url, timeout=45):
    endpoint = urlsplit(url)
    deadline = time.monotonic() + timeout
    while (remaining := deadline - time.monotonic()) > 0:
        conn = http.client.HTTPConnection(endpoint.hostname, endpoint.port, timeout=min(2, remaining))
        try:
            conn.request('GET', endpoint.path)
            if conn.getresponse().status == 200:
                return
        except (OSError, http.client.HTTPException):
            pass
        finally:
            conn.close()
        time.sleep(max(0, min(1, deadline - time.monotonic())))
    raise SetupError(f'Stalwart readiness probe timed out after {timeout}s at {url}')


def wait_admin(client):
    deadline = time.monotonic() + 60
    while True:
        try:
            get_settings(client)
            return
        except (OSError, http.client.HTTPException, SetupError):
            if time.monotonic() >= deadline:
                raise
            time.sleep(1)


def lookup(client, entity, filters):
    ids = client.call(f'x:{entity}/query', {'filter': filters})['ids']
    if ids:
        items = client.call(f'x:{entity}/get', {'ids': ids, 'properties': ['id', *filters]})['list']
        for item in items:
            if all(item.get(key) == value for key, value in filters.items()):
                return item['id']
    return None


def provision_mailboxes(admin, hostname, domain, boxes):
    domain_id = lookup(admin, 'Domain', {'name': domain})
    if domain_id is None:
        raise SetupError(f'Stalwart has no configured domain {domain}')
    for box in boxes:
        address = box['address']
        filters = {'name': address.split('@', 1)[0], 'domainId': domain_id}
        if lookup(admin, 'Account', filters) is None:
            user = {'@type': 'User', **filters, 'credentials': {'0': {'@type': 'Password', 'secret': box['password']}}}
            admin.call('x:Account/set', {'create': {'inbox': user}})
        client = Jmap(hostname, box['login'] + ':' + box['password'], tls=True)
        session = client.request('GET', '/jmap/session')
        if not session.get('primaryAccounts', {}).get('urn:ietf:params:jmap:mail'):
            raise SetupError(f'JMAP mail access unavailable for {address}')
        print('Mailbox ready:', address)


def run(options):
    import fcntl

    os.umask(0o077)
    root = options.shared_dir.resolve()
    runtime = root / 'runtime.env'
    receive = root / 'receive.json'
    admin_file = root / 'stalwart-admin.json'
    require_private(runtime)
    require_private(receive)
    options.domain = deployment_host('MCMS_MAIL_DOMAIN', options.domain, root)
    options.mx_host = deployment_host('MCMS_MX_HOST', options.mx_host, root)
    web_host = deployment_host('MCMS_WEB_HOST', options.web_host, root)
    check_tls_files(root)
    boxes = json.loads(receive.read_text(encoding='utf-8'))['mailboxes']
    if not boxes:
        raise SetupError('receive.json contains no mailboxes')
    for box in boxes:
        address = box['address']
        if not box.get('password') or box.get('login') != address or address.count('@') != 1 or not address.split('@')[0] or address.split('@')[1] != options.domain:
            raise SetupError('receive.json must contain mailbox addresses and logins for the bootstrap domain')

    lock = (root / '.bootstrap-receive.lock').open('a')
    with lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        lines = runtime.read_text(encoding='utf-8').splitlines(keepends=True)
        recovery_lines = [line for line in lines if line.lstrip().startswith('STALWART_RECOVERY_ADMIN=')]
        if len(recovery_lines) > 1:
            raise SetupError('runtime.env contains multiple recovery settings')
        compose_args = ['docker', 'compose', '--env-file', str(runtime), '-f', str(options.compose_file.resolve())]
        environment = os.environ.copy()
        environment.pop('STALWART_RECOVERY_ADMIN', None)
        environment.update(MCMS_MX_HOST=options.mx_host, MCMS_WEB_HOST=web_host)

        def compose(*args):
            subprocess.run([*compose_args, *args], env=environment, check=True)

        compose('up', '-d', '--no-deps', '--wait', 'stalwart')
        if not admin_file.exists():
            if not recovery_lines:
                raise SetupError('First bootstrap requires STALWART_RECOVERY_ADMIN in runtime.env or an existing stalwart-admin.json')
            recovery = recovery_lines[0].split('=', 1)[1].strip()
            if recovery[:1] in ('"', "'") and recovery[-1:] == recovery[0]:
                recovery = recovery[1:-1]
            if ':' not in recovery or not all(recovery.split(':', 1)):
                raise SetupError('Invalid recovery credential in runtime.env')
            client = Jmap(options.mx_host, recovery)
            bootstrap = {'defaultHostname': options.mx_host, 'defaultDomain': options.domain, 'requestTlsCertificate': False,
                         'generateDkimKeys': True, 'tracer': {'@type': 'Stdout', 'buffered': False, 'ansi': False}}
            wait_for_stalwart_http('http://127.0.0.1:18081/healthz/live')
            saved = client.call('x:Bootstrap/set', {'update': {'singleton': bootstrap}})['updated']['singleton']
            if not saved.get('username') or not saved.get('secret'):
                raise SetupError('Bootstrap returned no permanent administrator credentials')
            install_private(admin_file, json.dumps({'username': saved['username'], 'password': saved['secret']}) + '\n')
            compose('restart', 'stalwart')

        require_private(admin_file)
        credentials = json.loads(admin_file.read_text(encoding='utf-8'))
        auth = credentials['username'] + ':' + credentials['password']
        local = Jmap(options.mx_host, auth)
        secure = Jmap(options.mx_host, auth, tls=True)
        try:
            wait_admin(local)
        except (OSError, http.client.HTTPException, SetupError):
            if not recovery_lines:
                raise
            compose('restart', 'stalwart')
            wait_admin(local)
        provision_cert(local)
        if recovery_lines:
            kept = ''.join(line for line in lines if line not in recovery_lines)
            install_private(runtime, kept, replace=True)
            compose('up', '-d', '--no-deps', '--force-recreate', '--wait', 'stalwart')
        else:
            try:
                get_settings(secure)
            except (OSError, http.client.HTTPException):
                compose('restart', 'stalwart')
        wait_admin(secure)
        provision_mailboxes(secure, options.mx_host, options.domain, boxes)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description='Bootstrap the local Stalwart v1.0.3 receive deployment on the Linux server.')
    parser.add_argument('--shared-dir', type=Path, default=Path('/opt/mcms/shared'), help='directory mounted by receive.compose.yaml')
    parser.add_argument('--compose-file', type=Path, default=Path(__file__).with_name('receive.compose.yaml'))
    parser.add_argument('--domain', help='mail domain (MCMS_MAIL_DOMAIN), e.g. example.org')
    parser.add_argument('--mx-host', help='MX hostname on the mounted certificate (MCMS_MX_HOST), e.g. mx1.example.org')
    parser.add_argument('--web-host', help='public web hostname (MCMS_WEB_HOST), e.g. mail.example.org')
    try:
        run(parser.parse_args())
    except (SetupError, OSError, http.client.HTTPException, ValueError, KeyError, TypeError, IndexError, subprocess.CalledProcessError) as error:
        sys.exit(f'Bootstrap failed: {error}')
