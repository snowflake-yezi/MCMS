#!/usr/bin/env python3
import argparse
import http.cookiejar
import json
import runpy
import secrets
import smtplib
import ssl
import time
from email.message import EmailMessage
from email.utils import formatdate, make_msgid
from pathlib import Path
from urllib.error import HTTPError
from urllib.parse import quote, urlencode
from urllib.request import HTTPCookieProcessor, Request, build_opener


bootstrap = runpy.run_path(str(Path(__file__).with_name('bootstrap-receive.py')))


def check(cond, message):
    if not cond:
        raise RuntimeError(message)


class Web:
    def __init__(self, origin):
        self.origin = origin.rstrip('/') + '/api/v1/'
        self.client = build_opener(HTTPCookieProcessor(http.cookiejar.CookieJar()))

    def request(self, path, method='GET', data=None):
        req = Request(self.origin + path, data=None if data is None else json.dumps(data).encode(),
                      method=method, headers={'Content-Type': 'application/json'})
        with self.client.open(req, timeout=50) as reply:
            return json.load(reply)

    def denied(self, path, status, method='GET', data=None):
        try:
            self.request(path, method, data)
        except HTTPError as error:
            if error.code == status:
                return
            raise
        raise RuntimeError('Unexpected access to ' + path)


class LocalSMTP(smtplib.SMTP):
    def _get_socket(self, host, port, timeout):
        return super()._get_socket('127.0.0.1', port, timeout)


def recipient_status(host, address, helo):
    with LocalSMTP(host, 25, local_hostname=helo, timeout=30) as smtp:
        smtp.starttls(context=ssl.create_default_context())
        smtp.ehlo()
        code, _ = smtp.mail('')
        check(code == 250, f'SMTP MAIL FROM rejected with status {code}')
        return smtp.rcpt(address)[0]


def kernel_client(shared, hostname):
    admin = json.loads((shared / 'stalwart-admin.json').read_text())
    return bootstrap['Jmap'](hostname, admin['username'] + ':' + admin['password'], tls=True), bootstrap['lookup']


def cleanup(kernel, lookup, name, local):
    domain_id = lookup(kernel, 'Domain', {'name': name})
    if not domain_id:
        return
    account_id = lookup(kernel, 'Account', {'domainId': domain_id, 'name': local})
    if account_id:
        reply = kernel.call('x:Account/set', {'destroy': [account_id]})
        check(account_id in reply.get('destroyed', []), 'Could not remove test mailbox')
    for key_id in kernel.call('x:DkimSignature/query', {'filter': {'domainId': domain_id}})['ids']:
        reply = kernel.call('x:DkimSignature/get', {'ids': [key_id], 'properties': ['id', 'domainId']})
        if any(key['domainId'] == domain_id for key in reply['list']):
            kernel.call('x:DkimSignature/set', {'destroy': [key_id]})
    reply = kernel.call('x:Domain/set', {'destroy': [domain_id]})
    check(domain_id in reply.get('destroyed', []), 'Could not remove test domain')


def deliver_and_find(host, sender, recipient, address, member, helo):
    marker = secrets.token_hex(12)
    message = EmailMessage()
    message['From'] = sender
    message['To'] = recipient
    message['Subject'] = 'MCMS mailbox delivery check'
    message['Date'] = formatdate(localtime=False)
    message['Message-ID'] = make_msgid(domain=recipient.split('@', 1)[1])
    message.set_content('Mailbox verification ' + marker)

    with LocalSMTP(host, 25, local_hostname=helo, timeout=120) as smtp:
        smtp.starttls(context=ssl.create_default_context())
        smtp.send_message(message, from_addr='')
    query = 'messages?' + urlencode({'q': marker, 'mailbox': address})
    deadline = time.monotonic() + 90
    while not member.request(query)['items']:
        if time.monotonic() >= deadline:
            raise RuntimeError('Mailbox did not receive the SMTP message')
        time.sleep(2)
    return query


def verify(options):
    options.mx = bootstrap['deployment_host']('MCMS_MX_HOST', options.mx, options.shared_dir)
    if not options.web:
        options.web = 'https://' + bootstrap['deployment_host']('MCMS_WEB_HOST', None, options.shared_dir)
    admin = Web(options.web)
    login = dict(line.split('=', 1) for line in (options.shared_dir / 'web-login.txt').read_text().splitlines() if line)
    admin.request('login', 'POST', login)
    domains = 'admin/domains'
    original = admin.request(domains)['domains']
    marker = secrets.token_hex(12)
    name = 'mcms-check-' + marker + '.test'
    local = 'receipt'
    address = local + '@' + name
    password = secrets.token_urlsafe(24)
    kernel, lookup = kernel_client(options.shared_dir, options.mx)
    existing = lookup(kernel, 'Domain', {'name': name})
    check(not existing, 'Test domain already exists')
    try:
        item = admin.request(domains, 'POST', {'name': name})['domain']
        root = domains + '/' + quote(item['id'], safe='')
        check(item['name'] == name and item['dkimCount'] > 0, 'Unexpected domain or missing DKIM keys')
        admin.denied(domains, 409, 'POST', {'name': name})
        records = admin.request(root + '/dns')['records']
        check(any('._domainkey.' in record['name'] and 'p=' in record['value'] for record in records),
              'Missing DKIM public key in DNS records')
        created = admin.request(root + '/mailboxes', 'POST', {'localPart': local, 'password': password})['mailbox']
        check(created['address'] == address, 'Created mailbox address mismatch')
        admin.denied(root + '/mailboxes', 409, 'POST', {'localPart': local, 'password': secrets.token_urlsafe(27)})
        member = Web(options.web)
        user = member.request('login', 'POST', {'username': address, 'password': password})['user']
        check(user['admin'] is False, 'Mailbox login unexpectedly has admin privileges')
        boxes = member.request('mailboxes')['mailboxes']
        check([box['address'] for box in boxes] == [address], 'Unexpected mailbox access for member')
        member.denied(domains, 403)
        old_box = next((box['address'] for box in admin.request('mailboxes')['mailboxes'] if box['address'] != address), None)
        if old_box:
            member.denied('messages?' + urlencode({'mailbox': old_box}), 404)
        query = deliver_and_find(options.mx, old_box or address, address, address, member, options.helo)
        items = admin.request(query)['items']
        check(items, 'Missing from aggregate inbox')
        domain = admin.request(root, 'PATCH', {'catchAll': address})['domain']
        check(domain['catchAll'] == address, 'Could not set catch-all address')
        deliver_and_find(options.mx, old_box or address, 'uncatalogued@' + name, address, member, options.helo)
        domain = admin.request(root, 'PATCH', {'catchAll': ''})['domain']
        check(not domain['catchAll'], 'Could not clear catch-all address')
        domain = admin.request(root, 'PATCH', {'enabled': False})['domain']
        check(not domain['enabled'], 'Could not pause domain')
        admin.denied(root + '/mailboxes', 400, 'POST', {'localPart': 'while-paused', 'password': password})
        status = recipient_status(options.mx, address, options.helo)
        check(400 <= status < 500, 'Paused domain did not defer the SMTP recipient')
        domain = admin.request(root, 'PATCH', {'enabled': True})['domain']
        check(domain['enabled'], 'Could not resume domain')
        status = recipient_status(options.mx, address, options.helo)
        check(status == 250, 'Resumed domain is not accepting recipients')
        previous = {row['name'] for row in records if '._domainkey.' in row['name']}
        admin.request(root + '/dkim/rotate', 'POST', {})
        updated = {row['name'] for row in admin.request(root + '/dns')['records'] if '._domainkey.' in row['name']}
        check(previous < updated, 'New selector or old public key missing after rotation')
        admin.denied(root + '/dkim/rotate', 409, 'POST', {})
        checks = admin.request(root + '/dns/check', 'POST', {})
        check(checks['checkedAt'] and len(checks['checks']) == len(checks['records']), 'Incomplete DNS check')
        admin.request(domains + '/reconcile', 'POST', {})
        boxes = admin.request(root + '/mailboxes')['mailboxes']
        check(address in [box['address'] for box in boxes], 'Mailbox missing after reconciliation')
        records = admin.request(root + '/dns')['records']
        check(updated == {row['name'] for row in records if '._domainkey.' in row['name']},
              'DKIM selectors changed during reconciliation')
        print('PASS domain, DKIM, mailbox creation, duplicate protection, direct login, scoped access, SMTP receipt, search, catch-all, pause/resume, rotation, DNS and reconciliation.', flush=True)
    finally:
        cleanup(kernel, lookup, name, local)
        admin.request(domains + '/reconcile', 'POST', {})
        remaining = admin.request(domains)['domains']
        check(name not in [item['name'] for item in remaining], 'Test domain still listed after cleanup')
        print('Removed temporary .test domain and mailbox. Original domain count:', len(original), flush=True)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description='Verify the live directory using a temporary, reserved .test mail domain.')
    parser.add_argument('--web', help='web origin, e.g. https://mail.example.org (default host: MCMS_WEB_HOST)')
    parser.add_argument('--mx', help='MX hostname on the mounted certificate (MCMS_MX_HOST)')
    parser.add_argument('--helo', help='SMTP client hostname (defaults to the local hostname)')
    parser.add_argument('--shared-dir', type=Path, default=Path('/opt/mcms/shared'))
    verify(parser.parse_args())
