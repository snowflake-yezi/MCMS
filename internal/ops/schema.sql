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
