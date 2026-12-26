package domain

import (
	"testing"

	"mcms/internal/domaincore"
)

func TestMailboxAccessMigration(t *testing.T) {
	pool := ingressPool(t)
	ctx := t.Context()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	migrate := func() {
		t.Helper()
		if err := MigrateMailboxAccess(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	migrate()
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('d','example.org',true,'[]');
		INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES ('box@example.org','d','a');
		INSERT INTO mcms_mailbox_suspension(mailbox_uid,address,account_id)
			SELECT mailbox_uid,address,account_id FROM mcms_managed_mailbox;
		CREATE VIEW suspended AS SELECT m.address, m.aliases FROM mcms_mailbox_suspension s
			JOIN mcms_managed_mailbox m USING (address,mailbox_uid,account_id);`); err != nil {
		t.Fatal(err)
	}
	migrate()
	if _, err := pool.Exec(ctx, `CREATE TABLE mcms_session(auth_source text, mailbox_bindings jsonb, username text)`); err != nil {
		t.Fatal(err)
	}
	migrate()
	if _, err := pool.Exec(ctx, `CREATE TABLE mcms_sent_message(status text, mailbox_uid text)`); err != nil {
		t.Fatal(err)
	}
	migrate()
	migrate()
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM suspended WHERE address='box@example.org'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("migration broke the recipient view: count=%d err=%v", count, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_trigger WHERE tgenabled='O' AND
		((tgrelid='mcms_session'::regclass AND tgname='mcms_suspended_login') OR
		(tgrelid='mcms_sent_message'::regclass AND tgname='mcms_suspended_send'))`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("expected both guards after migration: count=%d err=%v", count, err)
	}
}

func TestMailboxAccessRequiresMatchingOwnership(t *testing.T) {
	active := domaincore.AccountAccess{ID: "a", DomainID: "d", EmailAddress: "box@example.org", Inherited: true}
	suspended := active
	suspended.Inherited = false
	suspended.Suspended = true
	custom := active
	custom.Inherited = false
	for _, tc := range []struct {
		blocked bool
		access  domaincore.AccountAccess
		want    MailboxAccess
	}{
		{false, active, MailboxEnabled},
		{true, active, MailboxPending},
		{true, suspended, MailboxDisabled},
		{false, suspended, MailboxUnmanaged},
		{false, custom, MailboxUnmanaged},
		{true, custom, MailboxUnmanaged},
	} {
		row := mailboxAccessRow{UID: "uid", Address: active.EmailAddress, DomainID: active.DomainID, AccountID: active.ID, Blocked: tc.blocked}
		if got := row.status(tc.access); got != tc.want {
			t.Fatalf("blocked=%v access=%+v got %s want %s", tc.blocked, tc.access, got, tc.want)
		}
		for _, field := range []*string{&row.AccountID, &row.Address, &row.DomainID} {
			before := *field
			*field = "other"
			if row.status(tc.access) != MailboxUnmanaged {
				t.Fatal("ownership change allowed an update")
			}
			*field = before
		}
	}
}
