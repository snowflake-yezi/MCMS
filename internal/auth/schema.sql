CREATE TABLE IF NOT EXISTS mcms_user (
 id text PRIMARY KEY, username text UNIQUE NOT NULL CHECK(username ~ '^[a-z0-9._@-]{2,64}$'),
 display_name text NOT NULL DEFAULT '', role text NOT NULL DEFAULT 'member' CHECK(role IN ('member','domain_admin','super_admin')),
 password_hash text NOT NULL, enabled boolean NOT NULL DEFAULT true, created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE mcms_user ADD COLUMN IF NOT EXISTS token_version bigint NOT NULL DEFAULT 1;
ALTER TABLE mcms_user ADD COLUMN IF NOT EXISTS last_login_at timestamptz;
CREATE TABLE IF NOT EXISTS mcms_user_domain_grant (
 user_id text NOT NULL REFERENCES mcms_user(id) ON DELETE CASCADE, domain_name text NOT NULL, PRIMARY KEY(user_id,domain_name)
);
CREATE TABLE IF NOT EXISTS mcms_user_mailbox_grant (
 user_id text NOT NULL REFERENCES mcms_user(id) ON DELETE CASCADE, mailbox_address text NOT NULL, PRIMARY KEY(user_id,mailbox_address)
);
ALTER TABLE mcms_user_mailbox_grant ADD COLUMN IF NOT EXISTS mailbox_uid text NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS mcms_session (
 token_hash text PRIMARY KEY CHECK(token_hash ~ '^[a-f0-9]{64}$'), auth_source text NOT NULL CHECK(auth_source IN ('config_user','db_user','mailbox')),
 user_id text NOT NULL DEFAULT '', username text NOT NULL, role text NOT NULL CHECK(role IN ('member','domain_admin','super_admin')),
 token_version bigint NOT NULL DEFAULT 0, mailbox_bindings jsonb NOT NULL DEFAULT '{}', created_at timestamptz NOT NULL DEFAULT now(),
 last_seen_at timestamptz NOT NULL DEFAULT now(), expires_at timestamptz NOT NULL, revoked_at timestamptz
);
CREATE INDEX IF NOT EXISTS mcms_session_expiry ON mcms_session(expires_at);
CREATE INDEX IF NOT EXISTS mcms_session_active_user ON mcms_session(user_id) WHERE revoked_at IS NULL;
ALTER TABLE mcms_session ADD COLUMN IF NOT EXISTS cred_version bigint NOT NULL DEFAULT 0;
