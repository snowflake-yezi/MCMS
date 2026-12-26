#!/usr/bin/env python3
import argparse
import base64
import hashlib
import hmac
import http.client
import json
import os
from pathlib import Path
import re
import runpy
import secrets
import subprocess
import sys


bootstrap = runpy.run_path(str(Path(__file__).with_name('bootstrap-receive.py')))
SetupError = bootstrap['SetupError']
NAME = 'mcms-domain-rcpt'
DOMAIN_ONLY_SCRIPT = '''require ["reject", "vnd.stalwart.expressions"];
if eval "query('mcms-domain-rcpt', 'SELECT 1::bigint WHERE NOT EXISTS (SELECT 1 FROM mcms_rcpt_policy.paused WHERE name = lower($1))', email_part(envelope.to, 'domain')) != 1" {
    reject "451 4.3.2 Recipient domain temporarily unavailable";
}
'''
SCRIPT = '''require ["reject", "vnd.stalwart.expressions"];
if eval "query('mcms-domain-rcpt', 'SELECT 1::bigint WHERE NOT EXISTS (SELECT 1 FROM mcms_rcpt_policy.paused WHERE name = split_part(lower($1),chr(64),2)) AND NOT EXISTS (SELECT 1 FROM mcms_rcpt_policy.suspended WHERE address = lower($1))', envelope.to) != 1" {
    reject "451 4.3.2 Recipient temporarily unavailable";
}
'''
STAGE = {'match': {'0': {'if': 'is_local_domain(rcpt_domain)', 'then': "'mcms-domain-rcpt'"}}, 'else': 'false'}


class Installer(bootstrap['Jmap']):
    def request(self, method, path, body=None):
        connection = bootstrap['LocalTLS'](self.hostname, 18443, timeout=90)
        try:
            connection.request(method, path, body, self.headers)
            response = connection.getresponse()
            if response.status != 200:
                raise SetupError(f'Stalwart returned HTTP {response.status}')
            return json.loads(response.read())
        finally:
            connection.close()


def password_verifier(password):
    salt = secrets.token_bytes(16)
    salted = hashlib.pbkdf2_hmac('sha256', password.encode(), salt, 4096)
    client = hmac.digest(salted, b'Client Key', 'sha256')
    server = hmac.digest(salted, b'Server Key', 'sha256')
    def encode(value):
        return base64.b64encode(value).decode('ascii')
    return f'SCRAM-SHA-256$4096:{encode(salt)}${encode(hashlib.sha256(client).digest())}:{encode(server)}'


def database(psql, credentials):
    role = credentials['username']
    if not re.fullmatch(r'mcms_rcpt_[0-9a-f]{16}', role):
        raise SetupError('Unexpected name for the SMTP lookup role')
    verifier = password_verifier(credentials['password'])
    sql = f'''BEGIN;
    SELECT pg_advisory_xact_lock(719651462);
    CREATE SCHEMA IF NOT EXISTS mcms_rcpt_policy;
    REVOKE ALL ON SCHEMA mcms_rcpt_policy FROM PUBLIC;
    CREATE OR REPLACE VIEW mcms_rcpt_policy.paused AS SELECT name FROM public.mcms_managed_domain WHERE NOT enabled;
    CREATE OR REPLACE VIEW mcms_rcpt_policy.suspended AS
        WITH blocked AS (
            SELECT m.address, m.aliases FROM public.mcms_mailbox_suspension s
            JOIN public.mcms_managed_mailbox m USING (address, mailbox_uid, account_id)
        )
        SELECT address FROM blocked
        UNION ALL
        SELECT lower(item->>'address') FROM blocked
        CROSS JOIN LATERAL jsonb_array_elements(aliases) item
        WHERE item->>'enabled'='true';
    REVOKE ALL ON mcms_rcpt_policy.paused FROM PUBLIC;
    REVOKE ALL ON mcms_rcpt_policy.suspended FROM PUBLIC;
    SELECT format('CREATE ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT', '{role}')
        WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '{role}') \\gexec
    ALTER ROLE {role} PASSWORD '{verifier}';
    ALTER ROLE {role} SET default_transaction_read_only = on;
    ALTER ROLE {role} SET statement_timeout = '2s';
    GRANT USAGE ON SCHEMA mcms_rcpt_policy TO {role};
    GRANT SELECT ON mcms_rcpt_policy.paused TO {role};
    GRANT SELECT ON mcms_rcpt_policy.suspended TO {role};
    COMMIT;
    '''
    result = subprocess.run([*psql, '-Xq', '-v', 'ON_ERROR_STOP=1'], input=sql, text=True, capture_output=True)
    if result.returncode:
        raise SetupError('Cannot provision the read-only PostgreSQL lookup. Check the domain and mailbox suspension migrations.')


def record(admin, entity, key):
    position = 0
    while True:
        ids = admin.call(f'x:{entity}/query', {'position': position, 'limit': 100})['ids']
        if not ids:
            return None
        items = admin.call(f'x:{entity}/get', {'ids': ids, 'properties': ['id', key]})['list']
        for item in items:
            if item.get(key) == NAME:
                return item['id']
        position += len(ids)


def stage(admin):
    current = admin.call('x:MtaStageRcpt/get', {'ids': ['singleton'], 'properties': ['script']})['list'][0]['script']
    if current != STAGE and (current.get('match') or current.get('else', '') not in ('', 'false')):
        raise SetupError('A custom SMTP RCPT script is already configured. Preserve its rules when integrating the pause policy.')
    return current


def reload(admin, action):
    result = admin.call('x:Action/set', {'create': {'reload': {'@type': action}}})
    if not result.get('created', {}).get('reload'):
        raise SetupError(f'Stalwart could not apply {action}')


def configure(admin, credentials, db_host, db_name):
    current = stage(admin)
    store = {'@type': 'PostgreSql', 'host': db_host, 'database': db_name, 'port': 5432, 'authUsername': credentials['username'],
             'authSecret': {'@type': 'Value', 'secret': credentials['password']}, 'poolMaxConnections': 4, 'connectTimeout': 2000}
    store_id = record(admin, 'StoreLookup', 'namespace')
    if store_id is None:
        admin.call('x:StoreLookup/set', {'create': {'lookup': {'namespace': NAME, 'store': store}}})
    else:
        previous = admin.call('x:StoreLookup/get', {'ids': [store_id], 'properties': ['store']})['list'][0]['store']
        if any(previous.get(key) != store[key] for key in ('@type', 'host', 'port', 'database', 'authUsername')):
            raise SetupError('Another lookup already uses the SMTP pause namespace')
    reload(admin, 'ReloadLookupStores')
    script_id = record(admin, 'SieveSystemScript', 'name')
    if script_id is None:
        admin.call('x:SieveSystemScript/set', {'create': {'pause': {'name': NAME, 'contents': SCRIPT, 'isActive': True}}})
    else:
        previous = admin.call('x:SieveSystemScript/get', {'ids': [script_id], 'properties': ['isActive', 'contents']})['list'][0]
        existing = previous.get('contents', '').strip()
        if not previous.get('isActive') or existing not in (SCRIPT.strip(), DOMAIN_ONLY_SCRIPT.strip()):
            raise SetupError('Another system Sieve script uses the SMTP pause name')
        if existing == DOMAIN_ONLY_SCRIPT.strip():
            admin.call('x:SieveSystemScript/set', {'update': {script_id: {'contents': SCRIPT}}})
    if current != STAGE:
        reload(admin, 'ReloadSettings')
        admin.call('x:MtaStageRcpt/set', {'update': {'singleton': {'script': STAGE}}})
    try:
        reload(admin, 'ReloadSettings')
    except (SetupError, OSError, http.client.HTTPException):
        if current != STAGE:
            admin.call('x:MtaStageRcpt/set', {'update': {'singleton': {'script': current}}})
            reload(admin, 'ReloadSettings')
        raise
    if stage(admin) != STAGE:
        raise SetupError('Stalwart did not retain the SMTP pause policy')


def run(options):
    import fcntl

    root = options.shared_dir.resolve()
    options.mx_host = bootstrap['deployment_host']('MCMS_MX_HOST', options.mx_host, root)
    if os.geteuid() != 0 or root.stat().st_uid != 0 or root.stat().st_mode & 0o022:
        raise SetupError('Use a root-owned, write-protected shared directory')
    os.umask(0o077)
    with (root / '.pause-install.lock').open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        admin_path = root / 'stalwart-admin.json'
        bootstrap['require_private'](admin_path)
        identity = json.loads(admin_path.read_text())
        admin = Installer(options.mx_host, identity['username'] + ':' + identity['password'], tls=True)
        stage(admin)
        path = root / 'smtp-pause.json'
        if not path.exists():
            credentials = {'username': 'mcms_rcpt_' + secrets.token_hex(8), 'password': secrets.token_urlsafe(48)}
            bootstrap['install_private'](path, json.dumps(credentials) + '\n')
        bootstrap['require_private'](path)
        if path.stat().st_uid != 0:
            raise SetupError('Use a root-owned SMTP policy configuration')
        credentials = json.loads(path.read_text())
        compose = ['docker', 'compose', '--env-file', str(root / 'runtime.env'), '-f', str(options.compose_file.resolve())]
        database([*compose, 'exec', '-T', 'postgres', 'psql', '-U', 'mcms', '-d', 'mcms'], credentials)
        configure(admin, credentials, 'postgres', 'mcms')
        print('Installed the SMTP recipient-domain policy with its read-only PostgreSQL view.')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description='Install SMTP 451 deferral for paused MCMS domains on Stalwart 1.0.3.')
    parser.add_argument('--shared-dir', type=Path, default=Path('/opt/mcms/shared'))
    parser.add_argument('--compose-file', type=Path, default=Path(__file__).with_name('receive.compose.yaml'))
    parser.add_argument('--mx-host', help='MX hostname on the mounted certificate (MCMS_MX_HOST)')
    try:
        run(parser.parse_args())
    except (SetupError, OSError, http.client.HTTPException, ValueError, KeyError, TypeError, IndexError) as error:
        sys.exit(f'SMTP pause provisioning failed: {error}')
