CREATE TABLE IF NOT EXISTS mcms_managed_domain (
    id text PRIMARY KEY,
    name text NOT NULL UNIQUE,
    enabled boolean NOT NULL,
    catch_all text NOT NULL DEFAULT '',
    dkim_count integer NOT NULL DEFAULT 0,
    records jsonb NOT NULL,
    checks jsonb NOT NULL DEFAULT '[]',
    health text NOT NULL DEFAULT 'unchecked',
    checked_at timestamptz
);
CREATE TABLE IF NOT EXISTS mcms_managed_mailbox (
    address text PRIMARY KEY,
    domain_id text NOT NULL REFERENCES mcms_managed_domain(id) ON DELETE CASCADE,
    account_id text NOT NULL DEFAULT '',
    used_bytes bigint NOT NULL DEFAULT 0,
    quota_bytes bigint NOT NULL DEFAULT 0,
    description text NOT NULL DEFAULT '',
    aliases jsonb NOT NULL DEFAULT '[]'
);
ALTER TABLE mcms_managed_mailbox ADD COLUMN IF NOT EXISTS account_id text NOT NULL DEFAULT '';
ALTER TABLE mcms_managed_mailbox ADD COLUMN IF NOT EXISTS used_bytes bigint NOT NULL DEFAULT 0;
ALTER TABLE mcms_managed_mailbox ADD COLUMN IF NOT EXISTS quota_bytes bigint NOT NULL DEFAULT 0;
ALTER TABLE mcms_managed_mailbox ADD COLUMN IF NOT EXISTS description text NOT NULL DEFAULT '';
ALTER TABLE mcms_managed_mailbox ADD COLUMN IF NOT EXISTS aliases jsonb NOT NULL DEFAULT '[]';
CREATE INDEX IF NOT EXISTS mcms_managed_mailbox_domain ON mcms_managed_mailbox(domain_id);
