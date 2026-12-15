package ops

import (
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/inbox"
)

func TestDraftLifecycle(t *testing.T) {
	s := outboundDB(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const box = "author@example.org"
	if _, err := s.pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES('d','example.org',true,'[]')`); err != nil {
		t.Fatal(err)
	}
	var uid string
	if err := s.pool.QueryRow(ctx, `INSERT INTO mcms_managed_mailbox(address,domain_id,aliases) VALUES($1,'d','[{"address":"alias@other.test","enabled":true}]') RETURNING mailbox_uid`, box).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	scope := DraftScope{Owner: "user:one", Mailboxes: map[string]string{box: uid}}
	t.Run("discard before late create", func(t *testing.T) {
		const key = "discarded-before-post"
		if err := s.DeleteDraftByCreateKey(ctx, scope, key); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SaveDraft(ctx, scope, "", Draft{MailboxID: box, CreateKey: key}); !errors.Is(err, ErrDraftCanceled) {
			t.Fatalf("late create: %v", err)
		}
		if count, err := s.CountDrafts(ctx, scope, box); err != nil || count != 0 {
			t.Fatal(count, err)
		}
	})
	d, err := s.SaveDraft(ctx, scope, "", Draft{MailboxID: box, FromAddress: "alias@other.test", Subject: "first", HTML: "<b>draft</b>", HTMLMode: true})
	if err != nil || !regexp.MustCompile(`^drf_[0-9a-f]{16}$`).MatchString(d.ID) {
		t.Fatal(d, err)
	}
	for _, foreign := range []DraftScope{{Owner: "config:one", Mailboxes: scope.Mailboxes}, {Owner: scope.Owner, Mailboxes: map[string]string{box: "stale"}}, {Owner: scope.Owner, Mailboxes: scope.Mailboxes, SenderDomains: []string{"example.org"}}} {
		rows, err := s.ListDrafts(ctx, foreign, box)
		if err != nil || len(rows) != 0 {
			t.Fatal(rows, err)
		}
		if err := s.DeleteDraft(ctx, foreign, d.ID, 0); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if _, err := s.SaveDraft(ctx, foreign, d.ID, Draft{MailboxID: box}); err == nil {
			t.Fatal("unauthorized overwrite")
		}
	}
	d.Subject = "updated"
	if _, err := s.SaveDraft(ctx, scope, d.ID, d); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListDrafts(ctx, scope, box)
	if err != nil || len(rows) != 1 || rows[0].Subject != "updated" || !rows[0].HTMLMode {
		t.Fatal(rows, err)
	}
	if err := s.DeleteDraft(ctx, scope, d.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO mcms_draft(id,owner_key,mailbox_id,mailbox_uid) SELECT 'fixture-'||i,$1,$2,$3 FROM generate_series(1,50) i`, scope.Owner, box, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE mcms_draft SET create_key='lost-response' WHERE id='fixture-1'`); err != nil {
		t.Fatal(err)
	}
	replay := d
	replay.CreateKey = "lost-response"
	if row, err := s.SaveDraft(ctx, scope, "", replay); err != nil || row.ID != "fixture-1" || row.Revision != 1 {
		t.Fatal(row, err)
	}
	if _, err := s.SaveDraft(ctx, scope, "", d); !errors.Is(err, ErrDraftLimit) {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM mcms_draft WHERE owner_key=$1`, scope.Owner); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`UPDATE mcms_managed_mailbox SET mailbox_uid='replacement' WHERE address=$1`, `DELETE FROM mcms_managed_mailbox WHERE address=$1`} {
		if _, err := s.SaveDraft(ctx, scope, "", d); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, sql, box); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM mcms_draft`).Scan(&count); err != nil || count != 0 {
			t.Fatal(count, err)
		}
		if _, err := s.SaveDraft(ctx, scope, "", d); !errors.Is(err, ErrUnauthorizedSender) {
			t.Fatal(err)
		}
		scope.Mailboxes[box] = "replacement"
	}
}

func TestMigrationWithPrivateTrigramSchema(t *testing.T) {
	admin := outboundDB(t)
	ctx := t.Context()
	name := randomID("trgm_test_", 8)
	// Extensions are database-wide. Use a private database so a concurrent test's indexes never move.
	if _, err := admin.pool.Exec(ctx, `CREATE DATABASE `+name+` TEMPLATE template0`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := admin.pool.Exec(ctx, `DROP DATABASE `+name); err != nil {
			t.Error(err)
		}
	}()
	cfg := admin.pool.Config()
	cfg.ConnConfig.Database = name
	cfg.ConnConfig.RuntimeParams["search_path"] = "public"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err = pool.Exec(ctx, `CREATE SCHEMA "ext-test"; CREATE EXTENSION pg_trgm WITH SCHEMA "ext-test"`); err != nil {
		t.Fatal(err)
	}
	s := New(pool)
	for range 2 {
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var schema string
	if err := pool.QueryRow(ctx, `SELECT n.nspname FROM pg_index i JOIN pg_opclass c ON c.oid=i.indclass[0] JOIN pg_namespace n ON n.oid=c.opcnamespace WHERE i.indexrelid='mcms_sent_search_idx'::regclass AND c.opcname='gin_trgm_ops'`).Scan(&schema); err != nil || schema != "ext-test" {
		t.Fatal(schema, err)
	}
}

func TestCancelConcurrentDraft(t *testing.T) {
	s := outboundDB(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err = lockDraftOwner(ctx, tx, "author"); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES('d','test',true,'[]');
 INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES('me@test','d','account');
 INSERT INTO mcms_draft(id,owner_key,mailbox_id,mailbox_uid,from_address,create_key) SELECT 'd','author',address,mailbox_uid,address,'key' FROM mcms_managed_mailbox;`)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- s.DeleteDraftByCreateKey(ctx, DraftScope{Owner: "author", Directory: &inbox.MailboxScope{AllManaged: true, StaticOwners: map[string]string{}}}, "key")
	}()
	select {
	case err := <-done:
		t.Fatalf("did not wait for create: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM mcms_draft`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
