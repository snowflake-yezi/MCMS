package domain

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const mailboxAccessSchema = `
CREATE TABLE IF NOT EXISTS mcms_mailbox_suspension (
    mailbox_uid text PRIMARY KEY,
    address text NOT NULL REFERENCES mcms_managed_mailbox(address) ON DELETE CASCADE,
    account_id text NOT NULL
);
CREATE OR REPLACE FUNCTION mcms_check_mailbox_suspension() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    uid text;
BEGIN
    IF TG_TABLE_NAME = 'mcms_session' THEN
        uid := NEW.mailbox_bindings ->> NEW.username;
    ELSE
        uid := NEW.mailbox_uid;
    END IF;
    IF EXISTS (SELECT FROM mcms_mailbox_suspension WHERE mailbox_uid=uid) THEN
        RAISE EXCEPTION 'mailbox suspended' USING ERRCODE='42501';
    END IF;
    RETURN NEW;
END $$;
DO $$
BEGIN
    IF to_regclass('mcms_session') IS NOT NULL THEN
        CREATE OR REPLACE TRIGGER mcms_suspended_login BEFORE INSERT ON mcms_session
            FOR EACH ROW WHEN (NEW.auth_source='mailbox') EXECUTE FUNCTION mcms_check_mailbox_suspension();
    END IF;
    IF to_regclass('mcms_sent_message') IS NOT NULL THEN
        CREATE OR REPLACE TRIGGER mcms_suspended_send BEFORE INSERT ON mcms_sent_message
            FOR EACH ROW WHEN (NEW.status='pending') EXECUTE FUNCTION mcms_check_mailbox_suspension();
    END IF;
END $$;
`

func MigrateMailboxAccess(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}) error {
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(78321940511209)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, mailboxAccessSchema)
		return err
	})
	if err != nil {
		return fmt.Errorf("migrate mailbox suspension: %w", err)
	}
	return nil
}
