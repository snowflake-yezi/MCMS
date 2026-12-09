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

CREATE TABLE IF NOT EXISTS mcms_inbox_message (
    mailbox_id text NOT NULL REFERENCES mcms_inbox_sync(mailbox_id),
    email_id text NOT NULL,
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
