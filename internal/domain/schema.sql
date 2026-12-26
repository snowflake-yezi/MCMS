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
ALTER TABLE mcms_managed_domain ADD COLUMN IF NOT EXISTS allocation_enabled boolean NOT NULL DEFAULT true;
ALTER TABLE mcms_managed_domain ADD COLUMN IF NOT EXISTS delete_pending boolean NOT NULL DEFAULT false;
ALTER TABLE mcms_managed_domain ADD COLUMN IF NOT EXISTS updated_at timestamptz NOT NULL DEFAULT now();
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
ALTER TABLE mcms_managed_mailbox ADD COLUMN IF NOT EXISTS mailbox_uid text NOT NULL DEFAULT '';
-- An address alone cannot establish ownership of pre-UID history.
DO $$
DECLARE legacy_count bigint;
BEGIN
    IF to_regclass('mcms_sent_message') IS NOT NULL THEN
        ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS mailbox_uid text NOT NULL DEFAULT '';
        ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS deliveries jsonb NOT NULL DEFAULT '[]';
        ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS deleted_at timestamptz;
        ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS references_header text NOT NULL DEFAULT '';
        ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS client_key text NOT NULL DEFAULT '';
        ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS retry_of text NOT NULL DEFAULT '';
        ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS recipient_hashes text[] NOT NULL DEFAULT '{}';
        ALTER TABLE mcms_sent_message ADD COLUMN IF NOT EXISTS client_key_hash text NOT NULL DEFAULT '';
        SELECT count(*) INTO legacy_count FROM mcms_sent_message WHERE mailbox_uid='' AND deleted_at IS NULL;
        IF legacy_count > 0 AND current_setting('mcms.allow_legacy_sent_scrub', true) IS DISTINCT FROM 'true' THEN
            RAISE EXCEPTION '% live pre-UID Sent rows: archive these rows privately, then set MCMS_ALLOW_LEGACY_SENT_SCRUB=true once before restarting', legacy_count;
        END IF;
        UPDATE mcms_sent_message s SET retry_of='',recipient_hashes='{}',client_key_hash='',relay_name='',size_bytes=0, deleted_at=now(),mailbox_id='',mailbox_uid='',from_address='',from_name='',to_addresses='{}',cc_addresses='{}',bcc_addresses='{}',subject='',text_body='',html_body='',message_id='',in_reply_to='',references_header='',client_key='',actor='',error_message='',attachments='[]',deliveries='[]'
        WHERE s.mailbox_uid='' AND s.deleted_at IS NULL;
    END IF;
    UPDATE mcms_managed_mailbox SET mailbox_uid='mbx_'||replace(gen_random_uuid()::text,'-','') WHERE mailbox_uid='';
END $$;
-- Generate the UID on every insert, including ON CONFLICT proposals.
CREATE OR REPLACE FUNCTION mcms_new_mailbox_uid() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.mailbox_uid := 'mbx_'||replace(gen_random_uuid()::text,'-','');
    RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER mcms_mailbox_uid_insert BEFORE INSERT ON mcms_managed_mailbox FOR EACH ROW EXECUTE FUNCTION mcms_new_mailbox_uid();
-- Cascaded domain deletes and reconciliation use the same receipt scrub.
CREATE OR REPLACE FUNCTION mcms_scrub_mailbox_history() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.mailbox_uid = OLD.mailbox_uid THEN RETURN NULL; END IF;
    IF to_regclass('mcms_draft') IS NOT NULL THEN
        DELETE FROM mcms_draft WHERE mailbox_id=OLD.address AND mailbox_uid=OLD.mailbox_uid;
    END IF;
    IF to_regclass('mcms_sent_message') IS NOT NULL THEN
        UPDATE mcms_sent_message SET deleted_at=now(),mailbox_id='',mailbox_uid='',from_address='',from_name='',to_addresses='{}',cc_addresses='{}',bcc_addresses='{}',subject='',text_body='',html_body='',message_id='',in_reply_to='',references_header='',client_key='',actor='',error_message='',attachments='[]',deliveries='[]'
        WHERE mailbox_id=OLD.address OR (OLD.mailbox_uid <> '' AND mailbox_uid=OLD.mailbox_uid);
    END IF;
    RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER mcms_mailbox_history_delete AFTER DELETE OR UPDATE OF mailbox_uid ON mcms_managed_mailbox FOR EACH ROW EXECUTE FUNCTION mcms_scrub_mailbox_history();
CREATE INDEX IF NOT EXISTS mcms_managed_mailbox_domain ON mcms_managed_mailbox(domain_id);

ALTER TABLE mcms_managed_mailbox ADD COLUMN IF NOT EXISTS cred_version bigint NOT NULL DEFAULT 1;
ALTER TABLE mcms_managed_mailbox ADD COLUMN IF NOT EXISTS cred_reset_pending boolean NOT NULL DEFAULT false;
CREATE TABLE IF NOT EXISTS mcms_static_mailbox(address text PRIMARY KEY, account_id text NOT NULL, mailbox_uid text NOT NULL DEFAULT gen_random_uuid()::text);

CREATE OR REPLACE FUNCTION mcms_clear_static_drafts() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.mailbox_uid = OLD.mailbox_uid THEN RETURN NULL; END IF;
    IF to_regclass('mcms_draft') IS NOT NULL THEN
        DELETE FROM mcms_draft WHERE mailbox_id=OLD.address AND mailbox_uid=OLD.mailbox_uid;
    END IF;
    RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER mcms_static_draft_cleanup AFTER DELETE OR UPDATE OF mailbox_uid ON mcms_static_mailbox FOR EACH ROW EXECUTE FUNCTION mcms_clear_static_drafts();

CREATE TABLE IF NOT EXISTS mcms_ingress_settings (
    id integer PRIMARY KEY CHECK (id = 1),
    mx_host text NOT NULL DEFAULT '',
    ip_mode text NOT NULL DEFAULT 'auto' CHECK (ip_mode IN ('auto', 'manual')),
    manual_addresses text NOT NULL DEFAULT '',
    detected_addresses text NOT NULL DEFAULT '',
    detected_at timestamptz,
    updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO mcms_ingress_settings (id) VALUES (1) ON CONFLICT DO NOTHING;

ALTER TABLE mcms_managed_domain ADD COLUMN IF NOT EXISTS default_quota_bytes bigint;
ALTER TABLE mcms_ingress_settings ADD COLUMN IF NOT EXISTS default_quota_bytes bigint NOT NULL DEFAULT 0;
ALTER TABLE mcms_ingress_settings ADD COLUMN IF NOT EXISTS directory_generation bigint NOT NULL DEFAULT 1;
