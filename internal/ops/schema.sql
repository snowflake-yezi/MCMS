CREATE TABLE IF NOT EXISTS mcms_mail_rule (
    id text PRIMARY KEY,
    name text NOT NULL,
    priority integer NOT NULL DEFAULT 100,
    enabled boolean NOT NULL DEFAULT true,
    domain_filter text NOT NULL DEFAULT '',
    mailbox_filter text NOT NULL DEFAULT '',
    from_pattern text NOT NULL DEFAULT '',
    subject_pattern text NOT NULL DEFAULT '',
    has_attachments boolean,
    action text NOT NULL,
    action_value text NOT NULL DEFAULT '',
    match_count bigint NOT NULL DEFAULT 0,
    last_matched_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS mcms_mail_rule_priority_idx ON mcms_mail_rule(priority ASC, created_at ASC);

CREATE TABLE IF NOT EXISTS mcms_outbound_relay (
    id text PRIMARY KEY,
    name text NOT NULL,
    provider text NOT NULL DEFAULT 'smtp_custom',
    host text NOT NULL,
    port integer NOT NULL DEFAULT 587,
    security text NOT NULL DEFAULT 'starttls',
    username text NOT NULL DEFAULT '',
    password text NOT NULL DEFAULT '',
    from_rewrite text NOT NULL DEFAULT '',
    daily_limit integer NOT NULL DEFAULT 0,
    enabled boolean NOT NULL DEFAULT true,
    is_default boolean NOT NULL DEFAULT false,
    last_test_ok boolean,
    last_test_message text NOT NULL DEFAULT '',
    last_test_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

UPDATE mcms_outbound_relay SET is_default=false WHERE id IN (
    SELECT id FROM mcms_outbound_relay WHERE is_default ORDER BY updated_at DESC, id OFFSET 1
);
CREATE UNIQUE INDEX IF NOT EXISTS mcms_outbound_relay_single_default
    ON mcms_outbound_relay ((true)) WHERE is_default = true;

CREATE TABLE IF NOT EXISTS mcms_domain_relay_route (
    domain_name text PRIMARY KEY,
    relay_id text REFERENCES mcms_outbound_relay(id) ON DELETE SET NULL,
    mode text NOT NULL DEFAULT 'relay',
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS mcms_audit_log (
    id text PRIMARY KEY,
    actor text NOT NULL,
    actor_type text NOT NULL DEFAULT 'admin',
    action text NOT NULL,
    resource_type text NOT NULL DEFAULT '',
    resource_id text NOT NULL DEFAULT '',
    summary text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'ok',
    ip_address text NOT NULL DEFAULT '',
    metadata jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS mcms_audit_log_created_idx ON mcms_audit_log(created_at DESC);
CREATE INDEX IF NOT EXISTS mcms_audit_log_action_idx ON mcms_audit_log(action);

CREATE TABLE IF NOT EXISTS mcms_sent_message (
    id text PRIMARY KEY,
    mailbox_id text NOT NULL,
    from_address text NOT NULL,
    from_name text NOT NULL DEFAULT '',
    to_addresses text[] NOT NULL DEFAULT '{}'::text[],
    cc_addresses text[] NOT NULL DEFAULT '{}'::text[],
    bcc_addresses text[] NOT NULL DEFAULT '{}'::text[],
    subject text NOT NULL DEFAULT '',
    text_body text NOT NULL DEFAULT '',
    html_body text NOT NULL DEFAULT '',
    message_id text NOT NULL DEFAULT '',
    in_reply_to text NOT NULL DEFAULT '',
    relay_id text NOT NULL DEFAULT '',
    relay_name text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'pending',
    error_message text NOT NULL DEFAULT '',
    attachments jsonb NOT NULL DEFAULT '[]'::jsonb,
    size_bytes bigint NOT NULL DEFAULT 0,
    actor text NOT NULL DEFAULT '',
    sent_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz
);
ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS pending_until timestamptz;
CREATE INDEX IF NOT EXISTS mcms_sent_pending_until_idx ON mcms_sent_message(pending_until) WHERE status='pending';
ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS deleted_at timestamptz;
ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS mailbox_uid text NOT NULL DEFAULT '';
ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS deliveries jsonb NOT NULL DEFAULT '[]';
DO $$ BEGIN
    IF NOT EXISTS (SELECT FROM pg_constraint WHERE conrelid='mcms_sent_message'::regclass AND conname='mcms_sent_message_delivery_status_check') THEN
        ALTER TABLE mcms_sent_message DROP CONSTRAINT IF EXISTS mcms_sent_message_status_check;
        ALTER TABLE mcms_sent_message ADD CONSTRAINT mcms_sent_message_delivery_status_check CHECK (status IN ('pending','sent','partial','failed','unknown'));
    END IF;
END $$;
ALTER TABLE mcms_sent_message ALTER COLUMN status SET DEFAULT 'pending';
CREATE INDEX IF NOT EXISTS mcms_sent_message_owner_idx ON mcms_sent_message(mailbox_id,mailbox_uid,sent_at DESC);
CREATE INDEX IF NOT EXISTS mcms_sent_message_mailbox_sent_idx ON mcms_sent_message (mailbox_id, sent_at DESC);
CREATE INDEX IF NOT EXISTS mcms_sent_message_relay_sent_idx ON mcms_sent_message (relay_id, sent_at DESC);

ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS retry_of text NOT NULL DEFAULT '';
ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS references_header text NOT NULL DEFAULT '';
ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS client_key text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS mcms_sent_retry_idx ON mcms_sent_message(retry_of) WHERE retry_of <> '';
ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS recipient_hashes text[] NOT NULL DEFAULT '{}';
ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS client_key_hash text NOT NULL DEFAULT '';
UPDATE mcms_sent_message SET recipient_hashes=ARRAY(
    SELECT encode(sha256(convert_to(addr,'UTF8')),'hex') FROM unnest(to_addresses||cc_addresses||bcc_addresses) addr
) WHERE mailbox_uid<>'' AND deleted_at IS NULL AND recipient_hashes='{}' AND cardinality(to_addresses||cc_addresses||bcc_addresses)>0;
UPDATE mcms_sent_message SET client_key_hash=encode(sha256(convert_to(mailbox_uid,'UTF8')||decode('00','hex')||convert_to(client_key,'UTF8')),'hex')
WHERE mailbox_uid<>'' AND client_key<>'' AND client_key_hash='';
CREATE UNIQUE INDEX IF NOT EXISTS mcms_sent_client_key_hash_uidx ON mcms_sent_message(client_key_hash) WHERE client_key_hash<>'';

ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS request_hash text NOT NULL DEFAULT '';

CREATE EXTENSION IF NOT EXISTS pg_trgm;
-- array_to_string is stable for arbitrary types; text elements need no conversion.
CREATE OR REPLACE FUNCTION mcms_search_addresses(text[]) RETURNS text
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$ SELECT array_to_string($1, ',') $$;
ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS search_text text GENERATED ALWAYS AS (
    subject || E'\n' || from_address || E'\n' || mcms_search_addresses(to_addresses || cc_addresses || bcc_addresses)
    || E'\n' || text_body || E'\n' || html_body
) STORED;
DO $$
DECLARE ext_schema text;
BEGIN
 SELECT n.nspname INTO STRICT ext_schema FROM pg_extension e JOIN pg_namespace n ON n.oid=e.extnamespace WHERE e.extname='pg_trgm';
 EXECUTE format('CREATE INDEX IF NOT EXISTS mcms_sent_search_idx ON mcms_sent_message USING gin(search_text %I.gin_trgm_ops) WHERE deleted_at IS NULL', ext_schema);
END $$;
CREATE INDEX IF NOT EXISTS mcms_sent_live_owner_idx ON mcms_sent_message(mailbox_id,mailbox_uid,sent_at DESC,id DESC) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS mcms_sent_by_message_id ON mcms_sent_message (mailbox_id, mailbox_uid, message_id)
    WHERE deleted_at IS NULL AND message_id <> '';
CREATE INDEX IF NOT EXISTS mcms_sent_by_in_reply_to ON mcms_sent_message (mailbox_id, mailbox_uid, in_reply_to)
    WHERE deleted_at IS NULL AND in_reply_to <> '' AND length(in_reply_to) <= 512;

CREATE TABLE IF NOT EXISTS mcms_draft_canceled_key (
    owner_key text NOT NULL,
    create_key text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_key, create_key)
);

CREATE TABLE IF NOT EXISTS mcms_draft (
    id text PRIMARY KEY,
    owner_key text NOT NULL,
    mailbox_id text NOT NULL,
    mailbox_uid text NOT NULL
);
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS from_address text NOT NULL DEFAULT '';
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS from_name text NOT NULL DEFAULT '';
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS to_addresses text[] NOT NULL DEFAULT '{}';
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS cc_addresses text[] NOT NULL DEFAULT '{}';
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS bcc_addresses text[] NOT NULL DEFAULT '{}';
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS subject text NOT NULL DEFAULT '';
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS text_body text NOT NULL DEFAULT '';
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS html_body text NOT NULL DEFAULT '';
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS html_mode boolean NOT NULL DEFAULT false;
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS in_reply_to text NOT NULL DEFAULT '';
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS references_header text NOT NULL DEFAULT '';
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS updated_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS created_at timestamptz NOT NULL DEFAULT now();
CREATE INDEX IF NOT EXISTS mcms_draft_owner_idx ON mcms_draft(owner_key,mailbox_id,mailbox_uid,updated_at DESC);
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS retry_of text NOT NULL DEFAULT '';
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS client_key text NOT NULL DEFAULT '';

ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS create_key text NOT NULL DEFAULT '';
ALTER TABLE mcms_draft ADD COLUMN IF NOT EXISTS revision bigint NOT NULL DEFAULT 1;
CREATE UNIQUE INDEX IF NOT EXISTS mcms_draft_owner_create_key_uidx ON mcms_draft(owner_key,create_key) WHERE create_key <> '';
