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
