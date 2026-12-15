"""Read-only checks for the local receive Compose project."""
from ipaddress import ip_network
import json
from pathlib import Path
import runpy
import subprocess
import sys

from recovery_credentials import require, settings


PROJECT = 'com.docker.compose.project'
VOLUMES = {
    'pgdata': ('postgres', '/var/lib/postgresql/data'),
    'mail_config': ('stalwart', '/etc/stalwart'),
    'mail_data': ('stalwart', '/var/lib/stalwart'),
}
BINDS = {
    'mcms': {'/run/config/receive.json': 'receive.json', '/run/config/directory.json': 'directory.json'},
    'stalwart': {'/run/mcms-tls': 'tls'},
    'caddy': {'/run/mcms-tls': 'tls'},
}


def docker(*args):
    return subprocess.check_output(['docker', *args], text=True, stderr=subprocess.DEVNULL)


def check_mounts(service, mounts, shared, project):
    for target, name in BINDS.get(service, {}).items():
        require(mounts.get(target) == ('bind', str(shared / name)), 'Compose mounts differ from shared directory')
    for name, (owner, target) in VOLUMES.items():
        if service == owner:
            require(mounts.get(target) == ('volume', f'{project}_{name}'), f'Unexpected {name} mount')
        for destination, mount in mounts.items():
            if mount == ('volume', f'{project}_{name}'):
                require((service, destination) == (owner, target), f'Conflicting {name} mount')


def check_layout(shared, env, project, policy):
    model = json.load(sys.stdin)
    require(model['name'] == project, 'Unexpected Compose project')
    require(shared.is_absolute() and shared == shared.resolve() and shared != Path('/'), 'Unsafe shared directory')
    if shared.exists():
        require(shared.is_dir() and shared.stat().st_uid == 0 and not shared.stat().st_mode & 0o022,
                'Shared directory must be root-owned and write-protected')
        for name in ('tls', 'acme', 'runtime.env', 'directory.json', 'receive.json'):
            require(not (shared / name).is_symlink(), 'Unexpected shared directory link')
    services = model['services']
    values, _ = settings(Path(env), policy == 'allow-legacy')
    require(services['mcms']['image'] == values['MCMS_IMAGE'], 'Compose image differs from runtime.env')
    pg = services['postgres']['environment']
    app = services['mcms']['environment']
    require(pg.get('POSTGRES_USER') == 'mcms' and pg.get('POSTGRES_DB', 'mcms') == 'mcms' and
            app.get('PGHOST') == 'postgres' and app.get('PGDATABASE') == app.get('PGUSER') == 'mcms' and
            pg.get('POSTGRES_PASSWORD') == app.get('PGPASSWORD') == values['MCMS_DB_PASSWORD'],
            'Compose PostgreSQL settings differ from runtime.env')
    for key in ('MCMS_SECRETS_KEY', 'MCMS_SECRETS_KEY_PREVIOUS', 'MCMS_MX_HOST'):
        require(app.get(key, '') == values.get(key, ''), f'Compose {key} differs from runtime.env')
    for service in ('mcms', 'caddy'):
        environment = services[service].get('environment', {})
        if 'MCMS_WEB_HOST' in environment:
            host = values.get('MCMS_WEB_HOST', '')
            require(host.strip(), 'Missing MCMS_WEB_HOST in runtime.env')
            require(environment['MCMS_WEB_HOST'] == host, 'Compose MCMS_WEB_HOST differs from runtime.env')
    require(model['networks']['default']['name'] == f'{project}_default' and
            not model['networks']['default'].get('external'), 'Unexpected Compose network')
    if f'{project}_default' in docker('network', 'ls', '--format', '{{.Name}}').splitlines():
        project_network(project)
    existing = set(docker('volume', 'ls', '-q').splitlines())
    for name, spec in model['volumes'].items():
        actual = f'{project}_{name}'
        require(spec['name'] == actual and not spec.get('external') and not spec.get('driver_opts')
                and spec.get('driver', 'local') == 'local', 'Unexpected Compose volume definition')
        if actual in existing:
            volume = json.loads(docker('volume', 'inspect', actual))[0]
            labels = volume.get('Labels') or {}
            require(volume['Name'] == actual and labels.get(PROJECT) == project and
                    labels.get('com.docker.compose.volume') == name and volume['Driver'] == 'local'
                    and not volume['Options'], f'Unexpected {name} volume ownership')
    require(VOLUMES.keys() <= model['volumes'].keys(), 'Missing Compose volumes')
    for service, spec in services.items():
        mounts = {v['target']: (v['type'], model['volumes'][v['source']]['name'] if v['type'] == 'volume'
                               else v['source']) for v in spec.get('volumes', [])}
        check_mounts(service, mounts, shared, project)

    # Inspect mounts/labels, not container environments. Include stopped project
    # containers: Compose may adopt them with --no-recreate.
    ids = docker('ps', '-aq').splitlines()
    if not ids:
        return
    template = '[{{json .Config.Labels}},{{json .Mounts}},{{.State.Running}},{{json .Name}}]'
    seen = set()
    for line in docker('inspect', '--type', 'container', '-f', template, *ids).splitlines():
        labels, mounted, running, name = json.loads(line)
        labels = labels or {}
        ours = labels.get(PROJECT) == project
        service = labels.get('com.docker.compose.service')
        if ours:
            require(service in services and service not in seen, 'Unexpected Compose project container')
            seen.add(service)
            mounts = {m['Destination']: (m['Type'], m.get('Name') or m['Source']) for m in mounted}
            check_mounts(service, mounts, shared, project)
        else:
            for key, spec in services.items():
                require(name[1:] not in (spec.get('container_name'), f'{project}-{key}-1', f'{project}_{key}_1'),
                        'Container belongs to another Compose project')
            for m in mounted:
                require(m.get('Name') not in {f'{project}_{v}' for v in VOLUMES}, 'Conflicting project volume')
                if running and m['Type'] == 'bind':
                    source = Path(m['Source']).resolve()
                    require(not (source.is_relative_to(shared) or shared.is_relative_to(source)),
                            'Shared directory in use by another project')


def project_network(project):
    info = json.loads(docker('network', 'inspect', f'{project}_default'))[0]
    labels = info['Labels'] or {}
    require(labels.get(PROJECT) == project and labels.get('com.docker.compose.network') == 'default',
            'Unexpected network ownership')
    return info


def network(root, project, action):
    info = project_network(project)
    cidrs = sorted(str(ip_network(c['Subnet'])) for c in info['IPAM']['Config'] if c.get('Subnet'))
    require(cidrs, 'Missing Compose network CIDRs')
    if action == 'backup':
        (root / '.networks').write_text(json.dumps(cidrs))
    elif cidrs != json.loads((root / 'manifest.json').read_text())['network_cidrs']:
        print(f'WARNING: Compose CIDRs changed to {cidrs}. Update Stalwart directory credential allowedIps '
              'and verify authenticated directory access before opening traffic.', file=sys.stderr)


def directory_check(shared):
    values, _ = settings(shared / 'runtime.env', True)
    if not values.get('MCMS_MX_HOST'):
        print('WARNING: No MCMS_MX_HOST; verify authenticated directory access manually', file=sys.stderr)
        return
    config = json.loads((shared / 'directory.json').read_text())
    bootstrap = runpy.run_path(str(Path(__file__).with_name('bootstrap-receive.py')))
    host = bootstrap['deployment_host']('MCMS_MX_HOST', values['MCMS_MX_HOST'], shared)
    client = bootstrap['Jmap'](host, config['username'] + ':' + config['password'], tls=True)
    require(client.call('x:Domain/query', {'limit': 1})['ids'], 'Authenticated directory query failed')
    print('Authenticated Stalwart directory query OK')
