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


def logical_checks(counts, legacy):
    return (STATS if 'mcms_mailbox_stats' in counts else '') + ('' if legacy else AUDIT)


def check_results(counts, legacy, checks):
    if 'mcms_mailbox_stats' in counts:
        require(checks and checks.pop(0) == '0', 'mcms_mailbox_stats parity failed')
    require(checks == ([] if legacy else ['0']), 'Corrupt MCMS rows detected')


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
        # Audit in the exporting transaction, even for online --postgres-only dumps.
        session.stdin.write('SHOW server_version;\n' + COUNTS + CREDENTIALS + '\\echo end\n')
        session.stdin.flush()
        version, counts, has_uid, credentials = (line.strip() for line in iter(session.stdout.readline, 'end\n'))
        counts, credentials = json.loads(counts), json.loads(credentials)
        schema = check_credentials(directory, counts, has_uid, credentials, policy == 'allow-legacy')
        legacy = schema == 'legacy'
        output, _ = session.communicate(logical_checks(counts, legacy) + 'COMMIT;\n')
        require(session.returncode == 0, 'Could not verify PostgreSQL snapshot')
        check_results(counts, legacy, output.splitlines())
    if mode == 'full':
        # Allow key preflight before even contacting the target Docker daemon.
        (directory / 'credential-checks.json').write_text(json.dumps(credentials['encrypted']))
    print(json.dumps({'postgres_version': version, 'table_counts': counts, 'schema_format': schema,
                      'logical_verified': not legacy}))


def audit(directory, psql):
    manifest = json.loads((directory / 'manifest.json').read_text())
    expected = manifest['table_counts']
    legacy = manifest['schema_format'] == 'legacy'
    sql = COUNTS + CREDENTIALS + logical_checks(expected, legacy)
    result = subprocess.check_output(psql, input=sql, text=True, stderr=subprocess.DEVNULL)
    counts, has_uid, credentials, *checks = result.splitlines()
    if json.loads(counts) != expected:
        sys.exit('Table set or row count mismatch')
    schema = check_credentials(directory, expected, has_uid, json.loads(credentials), legacy)
    require(schema == manifest['schema_format'], 'Schema format mismatch')
    check_results(expected, legacy, checks)
    if legacy:
        print(f'Verified legacy checkpoint: {len(expected)} tables; current row checks not applicable')
        return
    print(f'Verified {len(expected)} tables; mcms_mailbox_stats parity OK; corrupt rows: 0')


# bigserial normally creates mcms_inbox_message_sync_seq_seq. Resolve ownership
# first; older installations may instead have an explicitly named sequence.
SYNC_SEQUENCE = r"""
SELECT coalesce(
 (SELECT pg_get_serial_sequence('public.mcms_inbox_message', 'sync_seq')::regclass
  FROM information_schema.columns WHERE table_schema='public'
   AND table_name='mcms_inbox_message' AND column_name='sync_seq'),
 to_regclass('public.mcms_inbox_sync_seq')) AS seq \gset
"""


def high_water(psql):
    """Return the last issued value, zero for an unused sequence, or None if absent."""
    sql = SYNC_SEQUENCE + r"""
\if :{?seq}
SELECT format('SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM %s', :'seq'::regclass) \gexec
\endif
"""
    value = subprocess.check_output(psql, input=sql, text=True, stderr=subprocess.DEVNULL).strip()
    return int(value) if value else None


def prepare(directory, live, staged, minimum):
    previous = high_water(live) or 0
    restored = high_water(staged)
    legacy = json.loads((directory / 'manifest.json').read_text())['schema_format'] == 'legacy'
    require(restored is not None or legacy, 'Missing restored sync_seq sequence')
    restored_issued = restored or 0
    target = max(restored_issued, previous, minimum)
    sql = r"""
SELECT 'DELETE FROM public.mcms_session' WHERE to_regclass('public.mcms_session') IS NOT NULL \gexec
"""
    if target > restored_issued:
        require(restored is not None, 'Cannot advance missing legacy sync_seq sequence')
        target += 1000
        require(target < 2**63 - 1, 'Not enough sync_seq headroom')
        sql += SYNC_SEQUENCE + f"SELECT setval(:'seq'::regclass, {target}, true);\n"
    subprocess.run(staged, input=sql, text=True, check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    expected = target if restored is not None else None
    require(high_water(staged) == expected, 'Restored sync_seq high-water mismatch')
    print(f'sync_seq high-water: pre-restore={previous} snapshot={restored_issued} minimum={minimum} post-restore={target}')


if __name__ == '__main__':
    action, root, container, database, *args = sys.argv[1:]
    directory = Path(root)
    docker = ['docker', 'exec', '-i', container]
    client = [*docker, 'psql', '-XqAt', '-v', 'ON_ERROR_STOP=1', '-U', 'mcms', '-d']
    psql = [*client, database]
    try:
        if action == 'snapshot':
            snapshot(directory, docker, psql, *args)
        elif action == 'audit':
            audit(directory, psql)
        elif action == 'prepare':
            require(re.fullmatch(r'mcms_restoring_[0-9]{14}_[a-f0-9]{12}', database), 'Not a staging database')
            prepare(directory, [*client, 'mcms'], psql, int(args[0]))
        elif action == 'pause':
            # A database dump does not include the SMTP role or its ACLs.
            policy = runpy.run_path(str(Path(__file__).with_name('provision-pause.py')))
            policy['database'](psql, json.loads((directory / 'smtp-pause.json').read_text()))
        else:
            sys.exit(2)
    except Exception:
        sys.exit(f'PostgreSQL {action} failed; check schema and database access')
