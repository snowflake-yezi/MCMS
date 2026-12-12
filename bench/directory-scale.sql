-- Run with psql -X -f bench/directory-scale.sql on a disposable, empty PG17 DB.
\set ON_ERROR_STOP on
\pset pager off
\pset format unaligned
\if :{?mailboxes}
\else
  \set mailboxes 10000
\endif
\if :{?messages}
\else
  \set messages 100000
\endif
BEGIN;
SET LOCAL client_min_messages = warning;
SET LOCAL timezone = 'UTC';
CREATE SCHEMA directory_bench;
SET LOCAL search_path = directory_bench;
CREATE TEMP TABLE sizes (boxes int CHECK (boxes BETWEEN 50 AND 100000), mails int CHECK (mails > 0));
INSERT INTO sizes VALUES (:'mailboxes', :'messages');
\ir ../internal/domain/schema.sql
\ir ../internal/inbox/schema.sql
-- In production this index is built concurrently by internal/inbox/store.go.
CREATE INDEX mcms_inbox_by_message_id ON mcms_inbox_message(mailbox_id,message_id) WHERE message_id <> '';

INSERT INTO mcms_managed_domain(id,name,enabled,records,default_quota_bytes)
SELECT i::text, 'domain'||lpad(i::text,2,'0')||'.example', true, '[]', 1073741824 FROM generate_series(1,50) i;
INSERT INTO mcms_managed_mailbox(address,account_id,domain_id,used_bytes,quota_bytes,description,aliases)
SELECT 'user'||i||'@'||name, 'acct-'||i, id, (i::bigint*791983)%quota, quota, 'Team '||(i%11),
       jsonb_build_array(jsonb_build_object('address',
           (CASE WHEN i%3=0 THEN 'billing' ELSE 'support' END)||i||'@'||name, 'enabled', true))
FROM generate_series(1,:'mailboxes'::integer) i
JOIN mcms_managed_domain ON id=((i-1)%50+1)::text
CROSS JOIN LATERAL (SELECT 1073741824::bigint * (1+i%5) AS quota) q;
INSERT INTO mcms_inbox_sync(mailbox_id,email_state,scan_epoch)
SELECT address,'s1',1 FROM mcms_managed_mailbox;
INSERT INTO mcms_inbox_message(mailbox_id,email_id,message_id,subject,sender,recipients,
    received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch)
SELECT addr,'e'||i,'<order-'||i||'@shop.test>','订单 '||i,'sales@shop.test',addr,
       now()-((i::bigint*7919)%2592000)*interval '1 second',body,i%7<2,i%13=0,i%9=0,
       ARRAY[CASE WHEN i%11=0 THEN 'archive' WHEN i%17=0 THEN 'junk' ELSE 'inbox' END],
       concat_ws(E'\n','<order-'||i||'@shop.test>','订单 '||i,'sales@shop.test',addr,'',addr,
                 CASE WHEN i%9=0 THEN 'invoice.pdf' ELSE '' END,body),
       -- hanTerms: deduplicated unigrams and adjacent pairs, reset on punctuation.
       array_to_tsvector(ARRAY['订','单','订单','客','户','客户','申','户申','请','申请','开','请开','票','开票'] ||
           CASE WHEN refund THEN ARRAY['退','请退','款','退款']
                ELSE ARRAY['查','请查','询','查询','物','询物','流','物流'] END),1
FROM generate_series(1,:'messages'::integer) i
CROSS JOIN LATERAL (SELECT (i-1)%:'mailboxes'::integer+1 AS n, i%101=0 AS refund) r
CROSS JOIN LATERAL (SELECT 'user'||n||'@domain'||lpad(((n-1)%50+1)::text,2,'0')||'.example' AS addr,
    '客户申请开票，客户申请'||CASE WHEN refund THEN '退款' ELSE '查询物流' END AS body) b;
ANALYZE mcms_managed_mailbox;
ANALYZE mcms_static_mailbox;
ANALYZE mcms_ingress_settings;
ANALYZE mcms_mailbox_stats;
ANALYZE mcms_inbox_message;
SELECT version(),current_setting('shared_buffers'),current_setting('work_mem'),
       (SELECT count(*) FROM mcms_managed_domain) domains,
       (SELECT count(*) FROM mcms_managed_mailbox) mailboxes,
       count(*) stats,sum(total_count) indexed,pg_total_relation_size('mcms_inbox_message') message_bytes
FROM mcms_mailbox_stats;

-- Inlineable scopedOwners/scopedMailboxes with no explicit grants. The nonempty
-- exclusion list forces the same JSON filtering as a provisioned directory.
\set excluded 'directory-svc@domain01.example'
CREATE TEMP VIEW owners AS
 SELECT address,mailbox_uid,account_id,domain_id,cred_version,cred_reset_pending,
        used_bytes,quota_bytes,description,aliases AS raw_aliases FROM mcms_managed_mailbox WHERE account_id<>''
 UNION ALL
 SELECT address,mailbox_uid,account_id,'',0::bigint,false,0::bigint,0::bigint,'','[]'::jsonb
 FROM mcms_static_mailbox s WHERE account_id<>''
 AND NOT EXISTS (SELECT FROM mcms_managed_mailbox m WHERE m.address=s.address);
CREATE TEMP VIEW scoped AS
 SELECT o.*,lower(split_part(address,'@',2)) AS domain,coalesce(total_count,0) total_count,
 coalesce(unread_count,0) unread_count,coalesce(starred_count,0) starred_count,
 coalesce(inbox_count,0) inbox_count,coalesce(inbox_unread,0) inbox_unread,
 coalesce(archive_count,0) archive_count,coalesce(junk_count,0) junk_count,
 coalesce(trash_count,0) trash_count,last_received_at
 FROM owners o LEFT JOIN mcms_mailbox_stats st ON st.mailbox_id=o.address
 WHERE address <> ALL(ARRAY[:'excluded']);
CREATE TEMP VIEW boxes AS
 SELECT s.*, CASE WHEN jsonb_typeof(raw_aliases)<>'array' OR raw_aliases='[]' THEN '[]'::jsonb
 ELSE coalesce((SELECT jsonb_agg(a ORDER BY n) FROM jsonb_array_elements(raw_aliases) WITH ORDINALITY x(a,n)
 WHERE lower(a->>'address') <> ALL(ARRAY[:'excluded'])),'[]') END AS aliases FROM scoped s;
CREATE TEMP VIEW restricted AS
 SELECT s.*, CASE WHEN jsonb_typeof(raw_aliases)<>'array' OR raw_aliases='[]' THEN '[]'::jsonb
 ELSE coalesce((SELECT jsonb_agg(a ORDER BY n) FROM jsonb_array_elements(raw_aliases) WITH ORDINALITY x(a,n)
 WHERE lower(split_part(a->>'address','@',2))=ANY(ARRAY['domain01.example'])
 AND lower(a->>'address') <> ALL(ARRAY[:'excluded'])),'[]') END AS aliases
 FROM scoped s WHERE domain=ANY(ARRAY['domain01.example']);
\set columns 'address,mailbox_uid,account_id,domain_id,cred_version,cred_reset_pending,used_bytes,quota_bytes,description,aliases,total_count,unread_count,starred_count,inbox_count,inbox_unread,archive_count,junk_count,trash_count,last_received_at'
\set totals 'count(*),coalesce(sum(jsonb_array_length(aliases)),0),coalesce(sum(used_bytes),0),coalesce(sum(quota_bytes),0),coalesce(sum(total_count),0),coalesce(sum(unread_count),0),coalesce(sum(starred_count),0),coalesce(sum(inbox_count),0),coalesce(sum(inbox_unread),0),coalesce(sum(archive_count),0),coalesce(sum(junk_count),0),coalesce(sum(trash_count),0)'
\echo 1a Super admin summary and domain facets
EXPLAIN (ANALYZE, BUFFERS)
SELECT :totals,coalesce(domain,''),grouping(domain),count(*),coalesce(max(cfg.default_quota_bytes),
 (SELECT default_quota_bytes FROM mcms_ingress_settings WHERE id=1),0)
FROM boxes LEFT JOIN mcms_ingress_settings cfg ON cfg.id=1
GROUP BY GROUPING SETS ((domain),()) ORDER BY coalesce(domain,'') COLLATE "C";
\echo 1b Super admin usage page
EXPLAIN (ANALYZE, BUFFERS)
SELECT :columns FROM boxes ORDER BY CASE WHEN quota_bytes>0 THEN used_bytes::float8/quota_bytes ELSE 0 END DESC,
 used_bytes DESC,address COLLATE "C" LIMIT 50;
\echo 2a Domain admin managed=true alias q=billing facets
EXPLAIN (ANALYZE, BUFFERS)
SELECT :totals,coalesce(domain,''),grouping(domain),count(*) FILTER (WHERE address ILIKE '%billing%' ESCAPE '!'
 OR description ILIKE '%billing%' ESCAPE '!' OR EXISTS (SELECT FROM jsonb_array_elements(aliases) a WHERE a->>'address' ILIKE '%billing%' ESCAPE '!')),
 coalesce(max(cfg.default_quota_bytes),(SELECT default_quota_bytes FROM mcms_ingress_settings WHERE id=1),0)
FROM restricted LEFT JOIN mcms_ingress_settings cfg ON cfg.id=1
GROUP BY GROUPING SETS ((domain),()) ORDER BY coalesce(domain,'') COLLATE "C";
\echo 2b Domain admin managed=true alias q=billing page
EXPLAIN (ANALYZE, BUFFERS)
SELECT :columns FROM restricted WHERE address ILIKE '%billing%' ESCAPE '!' OR description ILIKE '%billing%' ESCAPE '!'
 OR EXISTS (SELECT FROM jsonb_array_elements(aliases) a WHERE a->>'address' ILIKE '%billing%' ESCAPE '!')
 ORDER BY (address='billing') DESC,address COLLATE "C" LIMIT 50;
\echo 3a ResolveMailbox
EXPLAIN (ANALYZE, BUFFERS)
SELECT :columns FROM boxes WHERE address='user1@domain01.example';
\echo 3b List ?address= facets with no further filters
EXPLAIN (ANALYZE, BUFFERS)
SELECT :totals,coalesce(domain,''),grouping(domain),count(*) FILTER (WHERE true),
 coalesce(max(cfg.default_quota_bytes),(SELECT default_quota_bytes FROM mcms_ingress_settings WHERE id=1),0)
FROM boxes LEFT JOIN mcms_ingress_settings cfg ON cfg.id=1 WHERE address='user1@domain01.example'
GROUP BY GROUPING SETS ((domain),()) ORDER BY coalesce(domain,'') COLLATE "C";
\echo 3c List ?address= bounded page
EXPLAIN (ANALYZE, BUFFERS)
SELECT :columns FROM boxes WHERE address='user1@domain01.example'
ORDER BY address COLLATE "C" LIMIT nullif(50::bigint,0) OFFSET 0;
\echo 4a Overview totals
EXPLAIN (ANALYZE, BUFFERS)
SELECT :totals FROM boxes;
\echo 4b Overview daily and last 24h
EXPLAIN (ANALYZE, BUFFERS)
SELECT (received_at AT TIME ZONE 'UTC')::date-(current_date-6),count(*),
 count(*) FILTER (WHERE received_at>=now()-interval '24 hours')
FROM mcms_inbox_message m JOIN owners o ON o.address=m.mailbox_id
WHERE address <> ALL(ARRAY[:'excluded']) AND received_at>=least((current_date-6)::timestamptz,now()-interval '24 hours') GROUP BY 1;
\set fields 'email_id,message_id,sync_seq,mailbox_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles'
\echo 4c Overview recent 8
EXPLAIN (ANALYZE, BUFFERS)
SELECT :fields,mailbox_uid,address FROM mcms_inbox_message m JOIN owners o ON o.address=m.mailbox_id
WHERE address <> ALL(ARRAY[:'excluded'])
ORDER BY received_at DESC,mailbox_id COLLATE "C",email_id COLLATE "C" LIMIT 8;
\echo 5 Aggregate inbox ownership and Chinese bigram, 50 plus lookahead
EXPLAIN (ANALYZE, BUFFERS)
SELECT :fields,mailbox_uid FROM mcms_inbox_message m JOIN (
 SELECT address,mailbox_uid FROM mcms_managed_mailbox WHERE account_id<>'' UNION ALL
 SELECT address,mailbox_uid FROM mcms_static_mailbox s
 WHERE NOT EXISTS (SELECT FROM mcms_managed_mailbox b WHERE b.address=s.address)
) o ON o.address=m.mailbox_id
WHERE NOT (mailbox_id=ANY(ARRAY[:'excluded'])) AND 'inbox'=ANY(folder_roles)
 AND search_vector @@ plainto_tsquery('simple','退 款 退款')
ORDER BY received_at DESC,mailbox_id COLLATE "C",email_id COLLATE "C" LIMIT 51;
PREPARE lookup(text[],text[],text,bigint,bigint) AS
SELECT :fields,''::text FROM mcms_inbox_message i
WHERE mailbox_id = ANY($1::text[]) AND NOT (mailbox_id = ANY($2::text[])) AND message_id=$3
 AND NOT EXISTS (SELECT FROM mcms_managed_mailbox m WHERE m.address=i.mailbox_id AND m.account_id='')
ORDER BY received_at DESC,mailbox_id COLLATE "C",email_id COLLATE "C" LIMIT $4 OFFSET $5;
\echo 6a Single mailbox exact message_id custom plan
SET LOCAL plan_cache_mode=force_custom_plan;
EXPLAIN (ANALYZE, BUFFERS) EXECUTE lookup(ARRAY['user1@domain01.example'],ARRAY[:'excluded'],'<order-1@shop.test>',51,0);
\echo 6b Single mailbox exact message_id generic plan
SET LOCAL plan_cache_mode=force_generic_plan;
EXPLAIN (ANALYZE, BUFFERS) EXECUTE lookup(ARRAY['user1@domain01.example'],ARRAY[:'excluded'],'<order-1@shop.test>',51,0);
DEALLOCATE lookup;
ROLLBACK;
