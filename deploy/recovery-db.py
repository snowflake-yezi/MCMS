"""Snapshot and audit the public MCMS tables. Called by the recovery scripts."""
import json
from pathlib import Path
import re
import runpy
import subprocess
import sys

from recovery_credentials import authenticate, require, settings


# Emit one JSON value even for tables with no rows. Identifiers come from PG.
COUNTS = r"""
SELECT 'SELECT json_object_agg(name,n) FROM (' ||
       string_agg(format('SELECT %L AS name,count(*) AS n FROM public.%I',tablename,tablename),' UNION ALL ')
       || ') counts'
FROM pg_tables WHERE schemaname='public' AND starts_with(tablename,'mcms_') \gexec
"""

# Only return encrypted values, never legacy plaintext. Older deployments may
# lack entire tables. Keep schema detection and these reads in the dump snapshot.
CREDENTIALS = r"""
SELECT count(*)=3 FROM information_schema.columns WHERE table_schema='public'
 AND table_name IN ('mcms_managed_mailbox','mcms_draft','mcms_sent_message') AND column_name='mailbox_uid';
SELECT 'SELECT json_build_object(''encrypted'',coalesce(json_agg(v) FILTER (WHERE starts_with(v,''enc:v1:'')),''[]''),
 ''plaintext'',count(*) FILTER (WHERE v<>'''' AND NOT starts_with(v,''enc:v1:''))) FROM (SELECT NULL::text AS v ' ||
 coalesce(string_agg(format('UNION ALL SELECT %I FROM public.%I ',col,tbl),''),'') || ') credentials'
FROM (VALUES ('mcms_outbound_relay','password'),('mcms_smtp_relay','password'),
             ('mcms_webhook_subscription','secret')) t(tbl,col)
WHERE to_regclass('public.'||tbl) IS NOT NULL \gexec
"""

STATS = """
WITH actual AS (
 SELECT mailbox_id,count(*) total_count,count(*) FILTER (WHERE unread) unread_count,
   count(*) FILTER (WHERE starred) starred_count,
   count(*) FILTER (WHERE 'inbox'=ANY(folder_roles)) inbox_count,
   count(*) FILTER (WHERE unread AND 'inbox'=ANY(folder_roles)) inbox_unread,
   count(*) FILTER (WHERE 'archive'=ANY(folder_roles)) archive_count,
   count(*) FILTER (WHERE 'junk'=ANY(folder_roles)) junk_count,
   count(*) FILTER (WHERE 'trash'=ANY(folder_roles)) trash_count,
   max(received_at) last_received_at
 FROM public.mcms_inbox_message GROUP BY mailbox_id
)
SELECT count(*) FROM actual a FULL JOIN public.mcms_mailbox_stats s USING(mailbox_id)
 WHERE to_jsonb(a) IS DISTINCT FROM to_jsonb(s);
"""

AUDIT = """
SELECT
 (SELECT count(*) FROM public.mcms_inbox_message
  WHERE mailbox_id='' OR email_id='' OR sync_seq<=0 OR sync_seq IS NULL OR NOT isfinite(received_at)) +
 (SELECT count(*) FROM public.mcms_managed_mailbox
  WHERE address='' OR mailbox_uid='' OR used_bytes<0 OR quota_bytes<0) +
 (SELECT count(*) FROM public.mcms_draft WHERE mailbox_id='' OR mailbox_uid='') +
 (SELECT count(*) FROM public.mcms_sent_message WHERE deleted_at IS NULL AND (mailbox_id='' OR mailbox_uid='')) +
 (SELECT count(*) FROM public.mcms_idempotency WHERE response_body ? 'password');
"""


def check_credentials(directory, counts, has_uid, credentials, allow_legacy):
    _, keys = settings(directory / 'runtime.env', allow_legacy)
    authenticate(credentials['encrypted'], keys)
    legacy = (not keys or has_uid != 't' or 'mcms_mailbox_stats' not in counts or credentials['plaintext'])
    require(not legacy or allow_legacy, 'Legacy schema or plaintext credentials require --allow-legacy')
    return 'legacy' if legacy else 'current'


def snapshot(directory, docker, psql, policy, mode):
    # Keep the exporting transaction alive until BOTH pg_dump processes finish.
    with subprocess.Popen(psql, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          stderr=subprocess.DEVNULL, text=True) as session:
        session.stdin.write('BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;\n'
                            'SELECT pg_export_snapshot();\n')
        session.stdin.flush()
        token = session.stdout.readline().strip()
        if not re.fullmatch('[0-9A-Fa-f-]+', token):
            sys.exit('Could not export a PostgreSQL snapshot')
        for name, option in [('postgres.dump', '-Fc'), ('schema.sql', '--schema-only')]:
            with (directory / name).open('xb') as out:
                subprocess.run([*docker, 'pg_dump', option, '--no-owner', '--no-acl',
                                '--snapshot', token, '-U', 'mcms', '-d', 'mcms'],
                               check=True, stdout=out, stdin=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        output, _ = session.communicate('SHOW server_version;\n' + COUNTS + CREDENTIALS + 'COMMIT;\n')
        if session.returncode:
            sys.exit('Could not count PostgreSQL tables')
    version, counts, has_uid, credentials = output.splitlines()
    counts, credentials = json.loads(counts), json.loads(credentials)
    schema = check_credentials(directory, counts, has_uid, credentials, policy == 'allow-legacy')
    if mode == 'full':
        # Allow key preflight before even contacting the target Docker daemon.
        (directory / 'credential-checks.json').write_text(json.dumps(credentials['encrypted']))
    print(json.dumps({'postgres_version': version, 'table_counts': counts, 'schema_format': schema}))


def audit(directory, psql):
    manifest = json.loads((directory / 'manifest.json').read_text())
    expected = manifest['table_counts']
    legacy = manifest['schema_format'] == 'legacy'
    sql = COUNTS + CREDENTIALS
    if 'mcms_mailbox_stats' in expected:
        sql += STATS
    if not legacy:
        sql += AUDIT
    result = subprocess.check_output(psql, input=sql, text=True, stderr=subprocess.DEVNULL)
    counts, has_uid, credentials, *checks = result.splitlines()
    if json.loads(counts) != expected:
        sys.exit('Table set or row count mismatch')
    schema = check_credentials(directory, expected, has_uid, json.loads(credentials), legacy)
    require(schema == manifest['schema_format'], 'Schema format mismatch')
    if 'mcms_mailbox_stats' in expected:
        require(checks.pop(0) == '0', 'mcms_mailbox_stats parity failed')
    if legacy:
        print(f'Verified legacy checkpoint: {len(expected)} tables; current row checks not applicable')
        return
    require(checks == ['0'], 'Corrupt MCMS rows detected')
    print(f'Verified {len(expected)} tables; mcms_mailbox_stats parity OK; corrupt rows: 0')


if __name__ == '__main__':
    action, root, container, database, *args = sys.argv[1:]
    directory = Path(root)
    docker = ['docker', 'exec', '-i', container]
    psql = [*docker, 'psql', '-XqAt', '-v', 'ON_ERROR_STOP=1', '-U', 'mcms', '-d', database]
    try:
        if action == 'snapshot':
            snapshot(directory, docker, psql, *args)
        elif action == 'audit':
            audit(directory, psql)
        elif action == 'pause':
            # A database dump does not include the SMTP role or its ACLs.
            policy = runpy.run_path(str(Path(__file__).with_name('provision-pause.py')))
            policy['database'](psql, json.loads((directory / 'smtp-pause.json').read_text()))
        else:
            sys.exit(2)
    except Exception:
        sys.exit(f'PostgreSQL {action} failed; check schema and database access')
