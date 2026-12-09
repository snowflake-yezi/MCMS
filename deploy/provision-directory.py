#!/usr/bin/env python3
import argparse
import http.client
import ipaddress
import json
import os
from pathlib import Path
import re
import runpy
import secrets
import stat
import subprocess
import sys
import tempfile


bootstrap = runpy.run_path(str(Path(__file__).with_name('bootstrap-receive.py')))
Jmap = bootstrap['Jmap']
SetupError = bootstrap['SetupError']
lookup = bootstrap['lookup']
MAIL = 'urn:ietf:params:jmap:mail'
CORE = 'urn:ietf:params:jmap:core'
DESCRIPTION = 'MCMS directory service'
RUNTIME_UID = 65532
PERMISSIONS = {
    'authenticate', 'impersonate', 'sysDomainQuery', 'sysDomainGet', 'sysDomainCreate', 'sysDomainUpdate', 'sysDomainDestroy',
    'sysDkimSignatureQuery', 'sysDkimSignatureGet', 'sysDkimSignatureCreate', 'sysDkimSignatureUpdate', 'sysDkimSignatureDestroy',
    'sysAccountQuery', 'sysAccountGet', 'sysAccountCreate', 'sysAccountUpdate', 'sysAccountDestroy',
}


def private_json(path, uid, mode=None):
    bootstrap['require_private'](path)
    info = path.lstat()
    if info.st_uid != uid or (mode is not None and (info.st_gid != uid or stat.S_IMODE(info.st_mode) != mode)):
        raise SetupError(f'Unexpected owner or mode on {path}')
    return json.loads(path.read_text(encoding='utf-8'))


def internal_ips(network_name):
    command = ['docker', 'network', 'inspect', '--format', '{{json .IPAM.Config}}', network_name]
    items = json.loads(subprocess.check_output(command, text=True))
    subnets = [ipaddress.ip_network(item['Subnet']) for item in items if item.get('Subnet')]
    if not subnets or not all(network.is_private and network.prefixlen > 0 for network in subnets):
        raise SetupError('Use a private Docker subnet for the directory credential')
    return dict.fromkeys(['127.0.0.1', '::1', *(str(network) for network in subnets)], True)


def canonical(address, domain):
    return address.lower() if '@' in address else f'{address.lower()}@{domain}'


def install_runtime(path, config):
    with tempfile.NamedTemporaryFile(dir=path.parent, mode='w', encoding='utf-8', delete=False) as handle:
        temporary = Path(handle.name)
        try:
            json.dump(config, handle)
            handle.write('\n')
            handle.flush()
            os.fchown(handle.fileno(), RUNTIME_UID, RUNTIME_UID)
            os.fchmod(handle.fileno(), 0o400)
            os.fsync(handle.fileno())
            os.replace(temporary, path)
            directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
            try:
                os.fsync(directory)
            finally:
                os.close(directory)
        finally:
            temporary.unlink(missing_ok=True)


def method_response(client, capabilities, method, arguments):
    payload = {'using': [CORE, *capabilities], 'methodCalls': [[method, arguments, 'check']]}
    response = client.request('POST', '/jmap/', json.dumps(payload))
    name, result, tag = response['methodResponses'][0]
    if tag != 'check':
        raise SetupError('Unexpected JMAP response tag')
    return name, result


def provision(admin, config, domain_id, ranges):
    local = config['username'].split('@')[0]
    account_filter = {'name': local, 'domainId': domain_id}
    permissions = {'@type': 'Merge', 'enabledPermissions': dict.fromkeys(sorted(PERMISSIONS), True)}
    account_id = lookup(admin, 'Account', account_filter)
    if account_id is None:
        user = {'@type': 'User', **account_filter, 'description': DESCRIPTION, 'permissions': permissions,
                'credentials': {'0': {'@type': 'Password', 'secret': config['password'], 'allowedIps': ranges}}}
        result = admin.call('x:Account/set', {'create': {'service': user}})
        account_id = result['created']['service']['id']
    properties = ['id', 'description', 'permissions', 'credentials']
    record = admin.call('x:Account/get', {'ids': [account_id], 'properties': properties})['list'][0]
    if record.get('description') != DESCRIPTION:
        raise SetupError('The selected account is not the provisioned directory service')
    policy = record['permissions']
    if policy.get('@type') != 'Merge' or set(policy.get('enabledPermissions', {})) != PERMISSIONS or policy.get('disabledPermissions'):
        admin.call('x:Account/set', {'update': {account_id: {'permissions': permissions}}})
        policy = admin.call('x:Account/get', {'ids': [account_id], 'properties': ['permissions']})['list'][0]['permissions']
    if policy.get('@type') != 'Merge' or set(policy.get('enabledPermissions', {})) != PERMISSIONS:
        raise SetupError('The directory service must inherit the mail user permissions that it provisions')
    credentials = record['credentials']
    if len(credentials) != 1:
        raise SetupError('Unexpected credential count on the directory service')
    password = next(iter(credentials.values()))
    expected = {ipaddress.ip_network(network) for network in ranges}
    published = {ipaddress.ip_network(network) for network in password.get('allowedIps', {})}
    if password.get('@type') != 'Password' or published != expected:
        raise SetupError('The directory password has unexpected network restrictions')
    return account_id


def verify(hostname, config, domain_id, service_id, mailbox, mailbox_id):
    service = Jmap(hostname, config['username'] + ':' + config['password'], tls=True)
    if service_id not in service.request('GET', '/jmap/session')['accounts']:
        raise SetupError('Directory login did not return its own account')
    domain_items = service.call('x:Domain/get', {'ids': [domain_id], 'properties': ['id', 'name', 'dnsZoneFile']})['list']
    if len(domain_items) != 1 or not domain_items[0].get('dnsZoneFile'):
        raise SetupError('Directory service could not read the domain DNS recommendations')
    if domain_id not in service.call('x:Domain/query', {'filter': {'name': domain_items[0]['name']}})['ids']:
        raise SetupError('Directory service could not query the configured domain')
    signatures = service.call('x:DkimSignature/query', {'filter': {'domainId': domain_id}, 'limit': 1})['ids']
    service.call('x:DkimSignature/get', {'ids': signatures, 'properties': ['id', 'publicKey']})
    address_filter = {'name': mailbox.split('@')[0], 'domainId': domain_id}
    if lookup(service, 'Account', address_filter) != mailbox_id:
        raise SetupError('Directory service could not resolve the verification mailbox')
    name, result = method_response(service, ['urn:stalwart:jmap'], 'x:SystemSettings/get', {'ids': ['singleton'], 'properties': ['id']})
    if name != 'error' or result.get('type') != 'forbidden':
        raise SetupError('Direct directory login failed the independent permission boundary check')
    delegated = Jmap(hostname, mailbox + '%' + config['username'] + ':' + config['password'], tls=True)
    session = delegated.request('GET', '/jmap/session')
    if session.get('primaryAccounts', {}).get(MAIL) != mailbox_id:
        raise SetupError('Delegated login did not return the requested mailbox')
    name, result = method_response(delegated, [MAIL], 'Mailbox/query', {'accountId': mailbox_id, 'filter': {'role': 'inbox'}, 'limit': 1})
    if name != 'Mailbox/query' or result.get('accountId') != mailbox_id or not result.get('ids'):
        raise SetupError('Delegated login could not locate the requested inbox')


def run(options):
    import fcntl

    os.umask(0o077)
    root = options.shared_dir.resolve()
    directory_info = root.stat()
    if os.geteuid() != 0 or directory_info.st_uid != 0 or directory_info.st_mode & 0o022:
        raise SetupError('Run as root and use a root-owned, write-protected shared directory')
    admin_path = root / 'stalwart-admin.json'
    runtime = root / 'directory.json'
    pending = root / '.directory-install.json'
    domain = bootstrap['deployment_host']('MCMS_MAIL_DOMAIN', options.domain, root)
    options.mx_host = bootstrap['deployment_host']('MCMS_MX_HOST', options.mx_host, root)
    mailbox = canonical(options.verify_mailbox, domain)
    with (root / '.directory-install.lock').open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        credentials = private_json(admin_path, 0)
        admin_address = canonical(credentials['username'], domain)
        if mailbox.count('@') != 1 or mailbox.split('@')[1] != domain or '%' in mailbox or mailbox == admin_address:
            raise SetupError('Choose an ordinary verification mailbox in the configured domain')
        admin = Jmap(options.mx_host, credentials['username'] + ':' + credentials['password'], tls=True)
        domain_id = lookup(admin, 'Domain', {'name': domain})
        if domain_id is None:
            raise SetupError('The configured domain does not exist')
        mailbox_id = lookup(admin, 'Account', {'domainId': domain_id, 'name': mailbox.split('@')[0]})
        if mailbox_id is None:
            raise SetupError('The verification mailbox does not exist')
        existing = private_json(runtime, RUNTIME_UID, 0o400) if runtime.exists() else None
        if existing is not None:
            config = dict(existing)
        else:
            if not pending.exists():
                fresh = {'username': f'mcms-directory-{secrets.token_hex(12)}@{domain}', 'password': secrets.token_urlsafe(48)}
                bootstrap['install_private'](pending, json.dumps(fresh) + '\n')
            config = private_json(pending, 0)
        if not re.fullmatch(r'mcms-directory-[0-9a-f]{24}@' + re.escape(domain), config['username']) or not config['password']:
            raise SetupError('The saved service identity does not match this installation')
        excluded = set(config.get('excludedMailboxes', [])) | {admin_address, config['username']}
        if mailbox in excluded:
            raise SetupError('The verification mailbox is excluded from directory access')
        config['excludedMailboxes'] = sorted(excluded)
        service_id = provision(admin, config, domain_id, internal_ips(options.docker_network))
        verify(options.mx_host, config, domain_id, service_id, mailbox, mailbox_id)
        if existing != config:
            install_runtime(runtime, config)
        if private_json(runtime, RUNTIME_UID, 0o400) != config:
            raise SetupError('The runtime file failed verification')
        if pending.exists():
            pending.unlink()
        print('Verified directory registry permissions, private network restrictions, delegated inbox access and 0400 runtime file.')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description='Provision the MCMS directory service for the local Stalwart receive deployment.')
    parser.add_argument('--shared-dir', type=Path, default=Path('/opt/mcms/shared'))
    parser.add_argument('--domain', help='mail domain (MCMS_MAIL_DOMAIN)')
    parser.add_argument('--mx-host', help='MX hostname on the mounted certificate (MCMS_MX_HOST)')
    parser.add_argument('--verify-mailbox', default='inbox')
    parser.add_argument('--docker-network', default='mcms-receive_default')
    try:
        run(parser.parse_args())
    except (SetupError, OSError, http.client.HTTPException, ValueError, KeyError, TypeError, IndexError, subprocess.CalledProcessError) as error:
        sys.exit(f'Directory provisioning failed: {error}')
