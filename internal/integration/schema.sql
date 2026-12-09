CREATE TABLE IF NOT EXISTS mcms_api_key (
    id text PRIMARY KEY,
    name text NOT NULL,
    key_prefix text NOT NULL,
    key_hash text NOT NULL UNIQUE,
    scopes text[] NOT NULL DEFAULT '{}',
    allowed_domains text[] NOT NULL DEFAULT '{}',
    enabled boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);

CREATE TABLE IF NOT EXISTS mcms_idempotency (
    key_id text NOT NULL,
    idem_key text NOT NULL,
    method text NOT NULL,
    path text NOT NULL,
    status_code integer NOT NULL,
    response_body jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (key_id, idem_key)
);

-- Scrub any pre-upgrade plaintext generated passwords retained in idempotency replay rows.
UPDATE mcms_idempotency
SET response_body = (response_body - 'password') || '{"passwordOnlyReturnedOnce":true}'::jsonb
WHERE response_body ? 'password';

CREATE INDEX IF NOT EXISTS mcms_idempotency_created_idx ON mcms_idempotency (created_at);

CREATE TABLE IF NOT EXISTS mcms_webhook_subscription (
    id text PRIMARY KEY,
    name text NOT NULL,
    target_url text NOT NULL,
    secret text NOT NULL,
    events text[] NOT NULL DEFAULT '{message.received}',
    filter_domains text[] NOT NULL DEFAULT '{}',
    filter_mailboxes text[] NOT NULL DEFAULT '{}',
    filter_sender text NOT NULL DEFAULT '',
    filter_subject text NOT NULL DEFAULT '',
    include_body boolean NOT NULL DEFAULT true,
    allow_private boolean NOT NULL DEFAULT false,
    enabled boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE mcms_webhook_subscription ADD COLUMN IF NOT EXISTS allow_private boolean NOT NULL DEFAULT false;

CREATE TABLE IF NOT EXISTS mcms_webhook_delivery (
    id text PRIMARY KEY,
    subscription_id text NOT NULL REFERENCES mcms_webhook_subscription(id) ON DELETE CASCADE,
    event_type text NOT NULL,
    mailbox_id text NOT NULL DEFAULT '',
    email_id text NOT NULL DEFAULT '',
    payload jsonb NOT NULL,
    status text NOT NULL DEFAULT 'pending',
    attempts integer NOT NULL DEFAULT 0,
    max_attempts integer NOT NULL DEFAULT 5,
    next_retry_at timestamptz NOT NULL DEFAULT now(),
    lease_until timestamptz,
    lease_token text NOT NULL DEFAULT '',
    last_http_status integer NOT NULL DEFAULT 0,
    last_duration_ms integer NOT NULL DEFAULT 0,
    last_response text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    completed_at timestamptz
);

ALTER TABLE mcms_webhook_delivery ADD COLUMN IF NOT EXISTS lease_until timestamptz;
ALTER TABLE mcms_webhook_delivery ADD COLUMN IF NOT EXISTS lease_token text NOT NULL DEFAULT '';

CREATE UNIQUE INDEX IF NOT EXISTS mcms_webhook_delivery_event_uidx
    ON mcms_webhook_delivery (subscription_id, event_type, mailbox_id, email_id)
    WHERE email_id <> '';

CREATE INDEX IF NOT EXISTS mcms_webhook_delivery_due_idx
    ON mcms_webhook_delivery (next_retry_at)
    WHERE status IN ('pending', 'retrying');

CREATE INDEX IF NOT EXISTS mcms_webhook_delivery_lease_idx
    ON mcms_webhook_delivery (lease_until)
    WHERE status = 'delivering';

CREATE INDEX IF NOT EXISTS mcms_webhook_delivery_recent_idx
    ON mcms_webhook_delivery (created_at DESC);
