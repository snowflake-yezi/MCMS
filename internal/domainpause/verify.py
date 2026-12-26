#!/usr/bin/env python3
import http.client
import json
import os
from pathlib import Path
import runpy
import secrets
import smtplib
import subprocess
import time


policy = runpy.run_path(str(Path(__file__).resolve().parents[2] / 'deploy' / 'provision-pause.py'))
bootstrap = policy['bootstrap']


class Admin(bootstrap['Jmap']):
    def __init__(self, port, credential):
        super().__init__('mx.active.test', credential)
        self.port = port

    def request(self, method, path, body=None):
        connection = http.client.HTTPConnection('127.0.0.1', self.port, timeout=90)
        try:
            connection.request(method, path, body, self.headers)
            response = connection.getresponse()
            if response.status != 200:
                raise RuntimeError(f'Fixture HTTP {response.status}')
            reply = json.loads(response.read())
            for name, result, tag in reply.get('methodResponses', []):
                failures = result.get('notCreated') or result.get('notUpdated') or ({'method': result} if name == 'error' else {})
                for error in failures.values():
                    raise RuntimeError(f'Fixture JMAP {name} {error.get("type")} {error.get("properties")} {error.get("description", "")}')
            return reply
        finally:
            connection.close()


def docker(*args, env=None, stdin=None):
    result = subprocess.run(['docker', *args], env=env, input=stdin, text=True, capture_output=True)
    if result.returncode:
        raise RuntimeError(f'Docker {args[0]} failed: {result.stderr.strip()}')
    return result.stdout.strip()


def wait(check):
    limit = time.monotonic() + 45
    while True:
        try:
            return check()
        except (OSError, RuntimeError, AssertionError, http.client.HTTPException, bootstrap['SetupError']):
            if time.monotonic() >= limit:
                raise
            time.sleep(0.5)


def verify():
    label = 'mcms-pause-lab-' + secrets.token_hex(5)
    db = label + '-pg'
    mail = label + '-mta'
    env = {**os.environ, 'POSTGRES_PASSWORD': secrets.token_urlsafe(32), 'STALWART_RECOVERY_ADMIN': 'lab:' + secrets.token_urlsafe(32)}
    docker('network', 'create', label)
    try:
        docker('run', '--rm', '-d', '--name', db, '--network', label, '--network-alias', 'postgres', '-e', 'POSTGRES_PASSWORD', 'postgres:17-alpine', env=env)
        docker('run', '--rm', '-d', '--name', mail, '--network', label, '-p', '127.0.0.1::25', '-p', '127.0.0.1::8080', '-e', 'STALWART_RECOVERY_ADMIN', 'stalwartlabs/stalwart:v1.0.3', env=env)
        def port(number):
            return int(docker('port', mail, str(number) + '/tcp').split(':')[-1])
        recovery = Admin(port(8080), env['STALWART_RECOVERY_ADMIN'])
        defaults = {'defaultHostname': 'mx.active.test', 'defaultDomain': 'active.test', 'requestTlsCertificate': False,
                    'generateDkimKeys': False, 'tracer': {'@type': 'Stdout', 'buffered': False, 'ansi': False}}
        issued = wait(lambda: recovery.call('x:Bootstrap/set', {'update': {'singleton': defaults}}))['updated']['singleton']
        docker('restart', mail)
        admin = Admin(port(8080), issued['username'] + ':' + issued['secret'])
        wait(lambda: admin.call('x:Domain/query', {}))
        smtp_port = port(25)
        first = bootstrap['lookup'](admin, 'Domain', {'name': 'active.test'})
        second = admin.call('x:Domain/set', {'create': {'second': {'name': 'paused.test', 'enable': True}}})['created']['second']['id']
        for domain_id in [first, second]:
            admin.call('x:Account/set', {'create': {'demo': {'@type': 'User', 'name': 'demo', 'domainId': domain_id}}})
        psql = ['exec', '-i', db, 'psql', '-U', 'postgres', '-d', 'postgres']
        def sql(statement):
            return docker(*psql, '-AtXq', '-v', 'ON_ERROR_STOP=1', stdin=statement)
        wait(lambda: sql('SELECT 1;'))
        sql('CREATE TABLE public.mcms_managed_domain(name text PRIMARY KEY, enabled boolean NOT NULL);')
        sql('CREATE TABLE public.mcms_managed_mailbox(address text PRIMARY KEY, mailbox_uid text, account_id text, aliases jsonb);')
        sql('CREATE TABLE public.mcms_mailbox_suspension(address text, mailbox_uid text, account_id text);')
        sql("""INSERT INTO public.mcms_managed_mailbox VALUES ('demo@active.test','uid1','id1','[{"address":"alias@active.test","enabled":true}]');""")
        sql("INSERT INTO public.mcms_managed_domain VALUES ('active.test', true), ('paused.test', true);")
        credentials = {'username': 'mcms_rcpt_' + secrets.token_hex(8), 'password': secrets.token_urlsafe(32)}
        for attempt in range(2):
            policy['database'](['docker', *psql], credentials)
            policy['configure'](admin, credentials, 'postgres', 'postgres')
        role = credentials['username']
        assert sql(f"SELECT has_table_privilege('{role}','mcms_rcpt_policy.paused','SELECT') AND NOT has_table_privilege('{role}','public.mcms_managed_domain','SELECT') AND NOT has_table_privilege('{role}','mcms_rcpt_policy.paused','UPDATE');") == 't'

        def rcpts(checks):
            with smtplib.SMTP('127.0.0.1', smtp_port, timeout=10) as client:
                client.ehlo('mx.active.test')
                assert client.mail('')[0] == 250
                for address, code in checks:
                    received, detail = client.rcpt(address)
                    assert received == code, f'{address}: expected {code}, got {received} {detail!r}'
        wait(lambda: rcpts([('demo@active.test', 250), ('demo@paused.test', 250)]))
        sql("INSERT INTO public.mcms_mailbox_suspension VALUES ('demo@active.test','uid1','id1');")
        rcpts([('demo@active.test', 451), ('alias@active.test', 451), ('demo@paused.test', 250)])
        sql("UPDATE public.mcms_managed_mailbox SET mailbox_uid='uid2';")
        rcpts([('demo@active.test', 250)])
        sql("UPDATE public.mcms_managed_domain SET enabled = false WHERE name = 'paused.test';")
        wait(lambda: rcpts([('demo@paused.test', 451), ('demo@active.test', 250), ('other@PAUSED.TEST', 451)]))
        print('SMTP accepted the active domain and deferred both paused recipients within one transaction.', flush=True)
        docker('restart', mail)
        smtp_port = port(25)
        wait(lambda: rcpts([('demo@paused.test', 451), ('demo@active.test', 250)]))
        sql("UPDATE public.mcms_managed_domain SET enabled = true WHERE name = 'paused.test';")
        rcpts([('demo@paused.test', 250), ('missing@paused.test', 550)])
        docker('stop', db)
        rcpts([('demo@active.test', 451)])
        print('SMTP retained the pause after restart, accepted the resumed mailbox and deferred on database outage.', flush=True)
    except Exception:
        events = subprocess.run(['docker', 'logs', '--tail', '150', mail], text=True, capture_output=True)
        for line in (events.stdout + events.stderr).splitlines():
            if any(word in line.lower() for word in ['sieve.', 'eval.', 'configuration error', 'configuration build', 'store.postgresql-error']):
                print(line[:500], flush=True)
        raise
    finally:
        for name in [mail, db]:
            subprocess.run(['docker', 'rm', '-f', name], capture_output=True)
        subprocess.run(['docker', 'network', 'rm', label], capture_output=True)


if __name__ == '__main__':
    verify()
