CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TABLE IF NOT EXISTS mcms_inbox_sync (
    mailbox_id text PRIMARY KEY,
    email_state text NOT NULL DEFAULT '',
    scan_epoch bigint NOT NULL DEFAULT 0,
    scan_position integer NOT NULL DEFAULT 0,
    scan_baseline text NOT NULL DEFAULT '',
    query_state text NOT NULL DEFAULT '',
    role_state text NOT NULL DEFAULT ''
);

ALTER TABLE mcms_inbox_sync ADD COLUMN IF NOT EXISTS scan_total integer NOT NULL DEFAULT 0;
ALTER TABLE mcms_inbox_sync ADD COLUMN IF NOT EXISTS scan_unstable boolean NOT NULL DEFAULT false;
ALTER TABLE mcms_inbox_sync ADD COLUMN IF NOT EXISTS scan_verifying boolean NOT NULL DEFAULT false;

CREATE TABLE IF NOT EXISTS mcms_inbox_message (
    mailbox_id text NOT NULL REFERENCES mcms_inbox_sync(mailbox_id),
    email_id text NOT NULL,
    message_id text NOT NULL DEFAULT '',
    subject text NOT NULL,
    sender text NOT NULL,
    recipients text NOT NULL,
    received_at timestamptz NOT NULL,
    snippet text NOT NULL,
    unread boolean NOT NULL,
    starred boolean NOT NULL,
    has_attachments boolean NOT NULL,
    folder_roles text[] NOT NULL,
    search_text text NOT NULL,
    search_vector tsvector NOT NULL,
    scan_epoch bigint NOT NULL,
    sync_seq bigserial,
    PRIMARY KEY (mailbox_id, email_id)
);

ALTER TABLE mcms_inbox_message ADD COLUMN IF NOT EXISTS message_id text NOT NULL DEFAULT '';
ALTER TABLE mcms_inbox_sync
    ADD COLUMN IF NOT EXISTS message_id_backfilled boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS message_id_backfill_cursor text NOT NULL DEFAULT '';
-- The body is the last segment of search_text. Keep its character count so
-- headers and attachment names containing line breaks cannot move the boundary.
-- Reuse the resumable metadata pass, never the delivery/sync sequence.
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid='mcms_inbox_message'::regclass
                   AND attname='body_chars' AND NOT attisdropped) THEN
        ALTER TABLE mcms_inbox_message ADD COLUMN body_chars integer CHECK (body_chars BETWEEN 0 AND 131072);
        UPDATE mcms_inbox_sync SET message_id_backfilled=false, message_id_backfill_cursor=''
        WHERE email_state<>'' OR scan_epoch<>0;
    END IF;
END $$;
ALTER TABLE mcms_inbox_message ADD COLUMN IF NOT EXISTS sync_seq bigserial;
CREATE UNIQUE INDEX IF NOT EXISTS mcms_inbox_sync_seq_uidx ON mcms_inbox_message (sync_seq);
CREATE INDEX IF NOT EXISTS mcms_inbox_by_mailbox_date ON mcms_inbox_message (mailbox_id, received_at DESC, email_id);
CREATE INDEX IF NOT EXISTS mcms_inbox_by_date ON mcms_inbox_message (received_at DESC, mailbox_id, email_id);
CREATE INDEX IF NOT EXISTS mcms_inbox_terms ON mcms_inbox_message USING gin (search_vector);
DO $$
DECLARE ext_schema text;
BEGIN
 SELECT n.nspname INTO STRICT ext_schema FROM pg_extension e JOIN pg_namespace n ON n.oid=e.extnamespace WHERE e.extname='pg_trgm';
 EXECUTE format('CREATE INDEX IF NOT EXISTS mcms_inbox_substrings ON mcms_inbox_message USING gin (search_text %I.gin_trgm_ops)', ext_schema);
END $$;

CREATE TABLE IF NOT EXISTS mcms_mailbox_stats (
    mailbox_id text PRIMARY KEY REFERENCES mcms_inbox_sync(mailbox_id) ON DELETE CASCADE,
    total_count bigint NOT NULL DEFAULT 0,
    unread_count bigint NOT NULL DEFAULT 0,
    starred_count bigint NOT NULL DEFAULT 0,
    inbox_count bigint NOT NULL DEFAULT 0,
    inbox_unread bigint NOT NULL DEFAULT 0,
    archive_count bigint NOT NULL DEFAULT 0,
    junk_count bigint NOT NULL DEFAULT 0,
    trash_count bigint NOT NULL DEFAULT 0,
    last_received_at timestamptz
);
CREATE TABLE IF NOT EXISTS mcms_inbox_schema_meta (
    key text PRIMARY KEY,
    applied_at timestamptz NOT NULL DEFAULT now()
);

CREATE OR REPLACE FUNCTION mcms_stats_insert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO mcms_mailbox_stats AS st
    SELECT mailbox_id,
        count(*) AS total_count,
        count(*) FILTER (WHERE unread) AS unread_count,
        count(*) FILTER (WHERE starred) AS starred_count,
        count(*) FILTER (WHERE 'inbox'=ANY(folder_roles)) AS inbox_count,
        count(*) FILTER (WHERE unread AND 'inbox'=ANY(folder_roles)) AS inbox_unread,
        count(*) FILTER (WHERE 'archive'=ANY(folder_roles)) AS archive_count,
        count(*) FILTER (WHERE 'junk'=ANY(folder_roles)) AS junk_count,
        count(*) FILTER (WHERE 'trash'=ANY(folder_roles)) AS trash_count,
        max(received_at) AS last_received_at
    FROM new_rows GROUP BY mailbox_id ORDER BY mailbox_id
    ON CONFLICT (mailbox_id) DO UPDATE SET
        total_count = st.total_count + excluded.total_count,
        unread_count = st.unread_count + excluded.unread_count,
        starred_count = st.starred_count + excluded.starred_count,
        inbox_count = st.inbox_count + excluded.inbox_count,
        inbox_unread = st.inbox_unread + excluded.inbox_unread,
        archive_count = st.archive_count + excluded.archive_count,
        junk_count = st.junk_count + excluded.junk_count,
        trash_count = st.trash_count + excluded.trash_count,
        last_received_at = greatest(st.last_received_at, excluded.last_received_at);
    RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER mcms_stats_insert AFTER INSERT ON mcms_inbox_message
REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION mcms_stats_insert();

CREATE OR REPLACE FUNCTION mcms_stats_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    WITH n AS (
    SELECT mailbox_id,
        count(*) AS total_count,
        count(*) FILTER (WHERE unread) AS unread_count,
        count(*) FILTER (WHERE starred) AS starred_count,
        count(*) FILTER (WHERE 'inbox'=ANY(folder_roles)) AS inbox_count,
        count(*) FILTER (WHERE unread AND 'inbox'=ANY(folder_roles)) AS inbox_unread,
        count(*) FILTER (WHERE 'archive'=ANY(folder_roles)) AS archive_count,
        count(*) FILTER (WHERE 'junk'=ANY(folder_roles)) AS junk_count,
        count(*) FILTER (WHERE 'trash'=ANY(folder_roles)) AS trash_count,
        max(received_at) AS last_received_at
    FROM new_rows GROUP BY mailbox_id
    ), o AS (
    SELECT mailbox_id,
        count(*) AS total_count,
        count(*) FILTER (WHERE unread) AS unread_count,
        count(*) FILTER (WHERE starred) AS starred_count,
        count(*) FILTER (WHERE 'inbox'=ANY(folder_roles)) AS inbox_count,
        count(*) FILTER (WHERE unread AND 'inbox'=ANY(folder_roles)) AS inbox_unread,
        count(*) FILTER (WHERE 'archive'=ANY(folder_roles)) AS archive_count,
        count(*) FILTER (WHERE 'junk'=ANY(folder_roles)) AS junk_count,
        count(*) FILTER (WHERE 'trash'=ANY(folder_roles)) AS trash_count,
        max(received_at) AS last_received_at
    FROM old_rows GROUP BY mailbox_id
    )
    INSERT INTO mcms_mailbox_stats AS st
    SELECT mailbox_id,
        coalesce(n.total_count,0) - coalesce(o.total_count,0),
        coalesce(n.unread_count,0) - coalesce(o.unread_count,0),
        coalesce(n.starred_count,0) - coalesce(o.starred_count,0),
        coalesce(n.inbox_count,0) - coalesce(o.inbox_count,0),
        coalesce(n.inbox_unread,0) - coalesce(o.inbox_unread,0),
        coalesce(n.archive_count,0) - coalesce(o.archive_count,0),
        coalesce(n.junk_count,0) - coalesce(o.junk_count,0),
        coalesce(n.trash_count,0) - coalesce(o.trash_count,0), n.last_received_at
    FROM n FULL JOIN o USING (mailbox_id) ORDER BY mailbox_id
    ON CONFLICT (mailbox_id) DO UPDATE SET
        total_count = st.total_count + excluded.total_count,
        unread_count = st.unread_count + excluded.unread_count,
        starred_count = st.starred_count + excluded.starred_count,
        inbox_count = st.inbox_count + excluded.inbox_count,
        inbox_unread = st.inbox_unread + excluded.inbox_unread,
        archive_count = st.archive_count + excluded.archive_count,
        junk_count = st.junk_count + excluded.junk_count,
        trash_count = st.trash_count + excluded.trash_count,
        last_received_at = greatest(st.last_received_at, excluded.last_received_at);
    DELETE FROM mcms_mailbox_stats WHERE total_count <= 0 AND mailbox_id IN (SELECT mailbox_id FROM old_rows);
    UPDATE mcms_mailbox_stats st SET last_received_at = (
        SELECT max(received_at) FROM mcms_inbox_message WHERE mailbox_id = st.mailbox_id
    ) FROM (SELECT mailbox_id, max(received_at) AS old_max FROM old_rows GROUP BY mailbox_id) o
    LEFT JOIN (SELECT mailbox_id, max(received_at) AS new_max FROM new_rows GROUP BY mailbox_id) n USING (mailbox_id)
    WHERE st.mailbox_id = o.mailbox_id AND o.old_max >= st.last_received_at AND (n.new_max IS NULL OR n.new_max < st.last_received_at);
    RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER mcms_stats_update AFTER UPDATE ON mcms_inbox_message
REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION mcms_stats_update();

CREATE OR REPLACE FUNCTION mcms_stats_delete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE mcms_mailbox_stats st SET
        total_count = st.total_count - o.total_count,
        unread_count = st.unread_count - o.unread_count,
        starred_count = st.starred_count - o.starred_count,
        inbox_count = st.inbox_count - o.inbox_count,
        inbox_unread = st.inbox_unread - o.inbox_unread,
        archive_count = st.archive_count - o.archive_count,
        junk_count = st.junk_count - o.junk_count,
        trash_count = st.trash_count - o.trash_count
    FROM (
    SELECT mailbox_id,
        count(*) AS total_count,
        count(*) FILTER (WHERE unread) AS unread_count,
        count(*) FILTER (WHERE starred) AS starred_count,
        count(*) FILTER (WHERE 'inbox'=ANY(folder_roles)) AS inbox_count,
        count(*) FILTER (WHERE unread AND 'inbox'=ANY(folder_roles)) AS inbox_unread,
        count(*) FILTER (WHERE 'archive'=ANY(folder_roles)) AS archive_count,
        count(*) FILTER (WHERE 'junk'=ANY(folder_roles)) AS junk_count,
        count(*) FILTER (WHERE 'trash'=ANY(folder_roles)) AS trash_count,
        max(received_at) AS last_received_at
    FROM old_rows GROUP BY mailbox_id
    ) o WHERE o.mailbox_id = st.mailbox_id;
    DELETE FROM mcms_mailbox_stats WHERE total_count <= 0 AND mailbox_id IN (SELECT mailbox_id FROM old_rows);
    UPDATE mcms_mailbox_stats st SET last_received_at = (
        SELECT max(received_at) FROM mcms_inbox_message WHERE mailbox_id = st.mailbox_id
    ) FROM (SELECT mailbox_id, max(received_at) AS old_max FROM old_rows GROUP BY mailbox_id) o
    WHERE st.mailbox_id = o.mailbox_id AND o.old_max >= st.last_received_at;
    RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER mcms_stats_delete AFTER DELETE ON mcms_inbox_message
REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION mcms_stats_delete();

DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION mcms_stats_insert() SET search_path = %I, pg_temp', current_schema());
    EXECUTE format('ALTER FUNCTION mcms_stats_update() SET search_path = %I, pg_temp', current_schema());
    EXECUTE format('ALTER FUNCTION mcms_stats_delete() SET search_path = %I, pg_temp', current_schema());
    IF NOT EXISTS (SELECT FROM mcms_inbox_schema_meta WHERE key='mailbox_stats_v1') THEN
        DELETE FROM mcms_mailbox_stats;
        INSERT INTO mcms_mailbox_stats
        SELECT mailbox_id,
        count(*) AS total_count,
        count(*) FILTER (WHERE unread) AS unread_count,
        count(*) FILTER (WHERE starred) AS starred_count,
        count(*) FILTER (WHERE 'inbox'=ANY(folder_roles)) AS inbox_count,
        count(*) FILTER (WHERE unread AND 'inbox'=ANY(folder_roles)) AS inbox_unread,
        count(*) FILTER (WHERE 'archive'=ANY(folder_roles)) AS archive_count,
        count(*) FILTER (WHERE 'junk'=ANY(folder_roles)) AS junk_count,
        count(*) FILTER (WHERE 'trash'=ANY(folder_roles)) AS trash_count,
        max(received_at) AS last_received_at
    FROM mcms_inbox_message GROUP BY mailbox_id;
        INSERT INTO mcms_inbox_schema_meta(key) VALUES ('mailbox_stats_v1');
    END IF;
END $$;
