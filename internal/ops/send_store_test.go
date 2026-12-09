package ops

import (
	"context"
	"encoding/json"
	"errors"
	"mcms/internal/domain"
	"mcms/internal/domaincore"
	"mcms/internal/testpg"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Each run gets a private schema, even when multiple packages share a test DB.
func outboundDB(t *testing.T) *Store {
	t.Helper()
	return outboundDBWithConnections(t, 1)
}

func outboundDBWithConnections(t *testing.T, connections int32) *Store {
	t.Helper()
	dsn := os.Getenv("MCMS_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("set MCMS_TEST_POSTGRES to an isolated PostgreSQL 17 database")
	}
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, cfg.ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	if err := testpg.EnsureTrigram(ctx, conn); err != nil {
		t.Fatal(err)
	}
	name := pgx.Identifier{randomID("outbound_test_", 10)}.Sanitize()
	if _, err = conn.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer conn.Close(context.Background())
		if _, err := conn.Exec(context.Background(), "DROP SCHEMA "+name+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg.ConnConfig.RuntimeParams["search_path"] = name
	cfg.MaxConns = connections
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return New(pool)
}
func TestOutboundUpgradeAndSubmission(t *testing.T) {
	s := outboundDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	migrate := func() {
		t.Helper()
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Reproduce the pre-UID directory and the earlier receipt schema.
	exec(`CREATE TABLE mcms_managed_domain(id text primary key,name text unique not null,enabled bool not null,records jsonb not null);
 CREATE TABLE mcms_managed_mailbox(address text primary key,domain_id text references mcms_managed_domain(id) on delete cascade);
 INSERT INTO mcms_managed_domain VALUES('d','example.org',true,'[]');
 INSERT INTO mcms_managed_mailbox VALUES('owner@example.org','d')`)
	// Keep this historical table independent of the migration under test.
	exec(`CREATE TABLE mcms_sent_message (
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
    sent_at timestamptz NOT NULL DEFAULT now()
)`)
	exec(`INSERT INTO mcms_sent_message(id,mailbox_id,from_address,status,relay_id,text_body,bcc_addresses) VALUES('legacy','owner@example.org','owner@example.org','sent','old-relay','previous owner','{private@example.org}')`)
	exec(`INSERT INTO mcms_sent_message(id,mailbox_id,from_address,relay_name,size_bytes) VALUES('future-static','static@example.org','private@example.org','old relay',456)`)
	exec(`DELETE FROM mcms_managed_mailbox; INSERT INTO mcms_managed_mailbox(address,domain_id) VALUES('owner@example.org','d')`)
	t.Setenv("MCMS_ALLOW_LEGACY_SENT_SCRUB", "")
	if err := s.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "2 live pre-UID Sent rows") || !strings.Contains(err.Error(), "MCMS_ALLOW_LEGACY_SENT_SCRUB=true") {
		t.Fatalf("expected actionable preflight refusal, got %v", err)
	}
	var untouched bool
	if err := s.pool.QueryRow(ctx, `SELECT mailbox_id='owner@example.org' AND text_body='previous owner' AND bcc_addresses='{private@example.org}' FROM mcms_sent_message WHERE id='legacy'`).Scan(&untouched); err != nil || !untouched {
		t.Fatal(untouched, err)
	}
	t.Setenv("MCMS_ALLOW_LEGACY_SENT_SCRUB", "true")
	migrate()
	var schemaReady bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass('mcms_draft') IS NOT NULL AND to_regclass('mcms_draft_canceled_key') IS NOT NULL AND
 (SELECT count(*)=3 FROM pg_index WHERE indisvalid AND indexrelid IN ('mcms_sent_search_idx'::regclass,'mcms_sent_client_key_hash_uidx'::regclass,'mcms_sent_retry_idx'::regclass)) AND
 EXISTS(SELECT FROM mcms_sent_message WHERE id='legacy' AND mailbox_uid='' AND request_hash='' AND retry_of='' AND client_key_hash='' AND search_text NOT LIKE '%previous owner%')`).Scan(&schemaReady); err != nil || !schemaReady {
		t.Fatal("legacy upgrade", schemaReady, err)
	}
	for _, identity := range []string{"", "static:static@example.org"} {
		if _, err := s.GetSentMessage(ctx, map[string]string{"static@example.org": identity}, "future-static"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	}
	var erased bool
	if err := s.pool.QueryRow(ctx, `SELECT deleted_at IS NOT NULL AND mailbox_id='' AND from_address='' AND relay_name='' AND size_bytes=0 FROM mcms_sent_message WHERE id='future-static'`).Scan(&erased); err != nil || !erased {
		t.Fatal(erased, err)
	}
	owner := "owner@example.org"
	ids := map[string]string{}
	var uid string
	if err := s.pool.QueryRow(ctx, `SELECT mailbox_uid FROM mcms_managed_mailbox`).Scan(&uid); err != nil || !strings.HasPrefix(uid, "mbx_") {
		t.Fatal(uid, err)
	}
	ids[owner] = uid
	if _, err := s.GetSentMessage(ctx, ids, "legacy"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM mcms_sent_message WHERE id='legacy' AND relay_id='old-relay' AND status='sent' AND sent_at>=date_trunc('day',clock_timestamp(),'UTC') AND deleted_at IS NOT NULL AND text_body='' AND bcc_addresses='{}'`).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	exec(`INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address) VALUES('valid',$1,$2,$1)`, owner, uid)
	exec(`INSERT INTO mcms_sent_message(id,mailbox_id,from_address) VALUES('unclaimed',$1,$1)`, owner)
	migrate()
	if _, err := s.GetSentMessage(ctx, ids, "unclaimed"); !errors.Is(err, ErrNotFound) {
		t.Fatal("claimed late legacy receipt", err)
	}
	if err := s.DeleteSentMessage(ctx, ids, "unclaimed"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	list, err := s.ListSentMessages(ctx, ids, "", "", 10, 0)
	if err != nil || list.Total != 1 {
		t.Fatal(list, err)
	}
	stale := map[string]string{owner: "previous-uid"}
	if list, err := s.ListSentMessages(ctx, stale, "", "", 10, 0); err != nil || list.Total != 0 {
		t.Fatal(list, err)
	}
	if _, err := s.GetSentMessage(ctx, stale, "valid"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.DeleteSentMessage(ctx, stale, "valid"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	exec(`INSERT INTO mcms_outbound_relay(id,name,host,port,security,daily_limit) VALUES('smtp','fixture','127.0.0.1',$1,'plain',1)`, ln.Addr().(*net.TCPAddr).Port)
	exec(`INSERT INTO mcms_domain_relay_route(domain_name,relay_id) VALUES('another.test','smtp'),('missing.test',null); INSERT INTO mcms_outbound_relay(id,name,host,enabled) VALUES('disabled','disabled','localhost',false); INSERT INTO mcms_domain_relay_route(domain_name,relay_id) VALUES('disabled.test','disabled')`)
	caps, err := s.SendCapabilities(ctx, []string{"example.org", "disabled.test", "missing.test"})
	if err != nil || len(caps.Routes) != 3 || !caps.Routes["example.org"].Available || caps.Routes["missing.test"].Available || caps.Routes["disabled.test"].Reason == "" || len(caps.DomainRoutes) != 1 {
		t.Fatal(caps, err)
	}
	emptyCaps, err := s.SendCapabilities(ctx, nil)
	wire, _ := json.Marshal(emptyCaps)
	if err != nil || emptyCaps.CanSend || len(emptyCaps.Routes) != 0 || strings.Contains(string(wire), "relayCount") || strings.Contains(string(wire), "defaultRelayName") {
		t.Fatal(string(wire), err)
	}
	if _, _, err := s.ResolveRelay(ctx, "missing.test", ""); !errors.Is(err, ErrRelayUnavailable) {
		t.Fatal(err)
	}
	in := sampleMail()
	in.MailboxID = owner
	in.MailboxUID = uid
	in.ClientKey = "draft-1"
	in.Text = ""
	type result struct {
		m   SentMessage
		err error
	}
	done := make(chan result, 1)
	go func() { m, err := s.SendMail(ctx, in); done <- result{m, err} }()
	ln.(*net.TCPListener).SetDeadline(time.Now().Add(4 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		select {
		case res := <-done:
			t.Fatal(res.err)
		default:
			t.Fatal(err)
		}
	}
	defer conn.Close()
	// SMTP is blocked on its greeting. A single-connection pool must still be usable.
	var pending string
	if err := s.pool.QueryRow(ctx, `SELECT id FROM mcms_sent_message WHERE relay_id='smtp' AND status='pending' AND deliveries->0->>'status'='pending'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSentMessage(ctx, ids, pending); !errors.Is(err, ErrDeletePending) {
		t.Fatal(err)
	}
	replay, err := s.SendMail(ctx, in)
	if err != nil || replay.ID != pending || replay.Status != "pending" || replay.Text != "正文" || replay.References != in.References {
		t.Fatal(replay, err)
	}
	for _, edit := range []func(*SendMailInput){func(i *SendMailInput) { i.To = []string{"changed@example.net"} }, func(i *SendMailInput) { i.Text = "edited" }} {
		changed := in
		edit(&changed)
		if _, err := s.SendMail(ctx, changed); !errors.Is(err, ErrIdempotencyMismatch) {
			t.Fatal("changed payload replay", err)
		}
	}
	in.ClientKey = "draft-2"
	revoked := in
	revoked.FromAddress = "old@example.org"
	if _, err := s.SendMail(ctx, revoked); !errors.Is(err, ErrUnauthorizedSender) {
		t.Fatal(err)
	}
	if _, err := s.SendMail(ctx, in); !errors.Is(err, ErrDailyLimitReached) {
		t.Fatal("missing pending reservation", err)
	}
	exec(`DELETE FROM mcms_managed_domain WHERE id='d'`)
	conn.Close()
	res := <-done
	if res.m.Status != "failed" || res.err == nil {
		t.Fatal(res)
	}
	var scrubbed bool
	if err := s.pool.QueryRow(ctx, `SELECT deleted_at IS NOT NULL AND mailbox_id='' AND mailbox_uid='' AND from_address='' AND subject='' AND bcc_addresses='{}' AND deliveries='[]' AND error_message='' AND status='failed' AND relay_id='smtp' FROM mcms_sent_message WHERE id=$1`, pending).Scan(&scrubbed); err != nil || !scrubbed {
		t.Fatal(scrubbed, err)
	}
	exec(`INSERT INTO mcms_managed_domain VALUES('d','example.org',true,'[]'); INSERT INTO mcms_managed_mailbox(address,domain_id) VALUES('owner@example.org','d')`)
	if _, err := s.SendMail(ctx, in); !errors.Is(err, ErrUnauthorizedSender) {
		t.Fatal("accepted stale UID", err)
	}
	if _, err := s.GetSentMessage(ctx, ids, "legacy"); !errors.Is(err, ErrNotFound) {
		t.Fatal("reused ownership", err)
	}
}

func TestFinalizeFailurePreservesReservation(t *testing.T) {
	s := outboundDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ln.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
	_, err = s.pool.Exec(ctx, `INSERT INTO mcms_outbound_relay(id,name,host,port,security,daily_limit) VALUES('r','test','127.0.0.1',$1,'plain',1)`, ln.Addr().(*net.TCPAddr).Port)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.pool.Exec(ctx, `CREATE FUNCTION reject_finalize() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture'; END $$; CREATE TRIGGER reject_finalize BEFORE UPDATE OF status ON mcms_sent_message FOR EACH ROW EXECUTE FUNCTION reject_finalize()`)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			err = smtpScript(conn, "PLAIN", []smtpStep{{"MAIL FROM:<owner@example.org>", "250 ok"}, {"RCPT TO:<User@example.net>", "250 ok"}, {"DATA", "354 send"}, {"QUIT", "221 bye"}}, nil)
		}
		done <- err
	}()
	in := SendMailInput{MailboxID: "owner@example.org", MailboxUID: "static:owner@example.org", To: []string{"User@example.net"}, Subject: "test"}
	in.ClientKey = "open:interrupted"
	saved, err := s.SendMail(ctx, in)
	if fixtureErr := <-done; fixtureErr != nil {
		t.Fatal(fixtureErr)
	}
	if err == nil || saved.ID == "" || saved.Status != "pending" || !strings.Contains(err.Error(), "未能保存") {
		t.Fatal(saved, err)
	}
	receipt, err := s.GetSentMessage(ctx, map[string]string{in.MailboxID: in.MailboxUID}, saved.ID)
	if err != nil || receipt.Status != "pending" || receipt.Deliveries[0].Status != "pending" {
		t.Fatal(receipt, err)
	}
	if _, err = s.pool.Exec(ctx, `DROP TRIGGER reject_finalize ON mcms_sent_message; UPDATE mcms_sent_message SET pending_until=clock_timestamp() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	replay, err := s.SendMail(ctx, in)
	if err != nil || replay.ID != saved.ID || replay.Status != "unknown" || replay.ErrorMessage != interruptedDelivery || len(replay.Deliveries) != 1 || replay.Deliveries[0].Status != "unknown" || replay.Deliveries[0].Error != interruptedDelivery {
		t.Fatal(replay, err)
	}
	in.Subject = "different"
	if _, err = s.SendMail(ctx, in); !errors.Is(err, ErrIdempotencyMismatch) {
		t.Fatal(err)
	}
	in.ClientKey = "new"
	if _, err = s.SendMail(ctx, in); !errors.Is(err, ErrDailyLimitReached) {
		t.Fatal(err)
	}
}

func TestConcurrentRetryOfRetry(t *testing.T) {
	s := outboundDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// Run reservations on independent connections against the same private schema.
	cfg := s.pool.Config()
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s = New(pool)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const owner = "from@example.org"
	const dest = "failed@example.org"
	owners := map[string]string{owner: "static:" + owner}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, err = s.pool.Exec(ctx, `INSERT INTO mcms_outbound_relay(id,name,host,port,security) VALUES('r','test','127.0.0.1',$1,'plain')`, ln.Addr().(*net.TCPAddr).Port)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,status,to_addresses,bcc_addresses,deliveries,retry_of) VALUES
 ('parent',$1,$2,$1,'unknown','{unknown@example.org,other@example.org}','{failed@example.org}','[{"status":"failed","recipients":["other@example.org"]},{"status":"unknown","recipients":["unknown@example.org"]},{"status":"failed","recipients":["failed@example.org"]}]',''),
 ('child',$1,$2,$1,'failed','{}','{failed@example.org}','[{"status":"failed","recipients":["failed@example.org"]}]','parent')`, owner, owners[owner])
	if err != nil {
		t.Fatal(err)
	}
	get := func() SentMessage {
		t.Helper()
		m, err := s.GetSentMessage(ctx, owners, "parent")
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if got := get().RetryableRecipients; len(got.To) != 1 || got.To[0] != "other@example.org" || len(got.Bcc) != 1 || got.Bcc[0] != dest {
		t.Fatal(got)
	}
	in := SendMailInput{MailboxID: owner, MailboxUID: owners[owner], RetryOf: "child", Bcc: []string{dest}, Subject: "retry"}
	bad := in
	bad.To = []string{"unknown@example.org"}
	if _, err := s.SendMail(ctx, bad); !errors.Is(err, ErrRetryConflict) {
		t.Fatal(err)
	}
	type result struct {
		m   SentMessage
		err error
	}
	done := make(chan result, 2)
	for _, parent := range []string{"parent", "child"} {
		go func() {
			attempt := in
			attempt.RetryOf = parent
			attempt.ClientKey = "retry-" + parent
			m, err := s.SendMail(ctx, attempt)
			done <- result{m, err}
		}()
	}
	ln.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	select {
	case res := <-done:
		if !errors.Is(res.err, ErrRetryConflict) {
			t.Fatal(res)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if got := get().RetryableRecipients; len(got.Bcc) != 0 {
		t.Fatal("pending claim", got)
	}
	if err := smtpScript(conn, "PLAIN", []smtpStep{{"MAIL FROM:<from@example.org>", "250 ok"}, {"RCPT TO:<failed@example.org>", "250 ok"}, {"DATA", "354 send"}, {"QUIT", "221 bye"}}, nil); err != nil {
		t.Fatal(err)
	}
	res := <-done
	if res.err != nil || res.m.RetryOf != "parent" || res.m.Status != "sent" {
		t.Fatal(res)
	}
	if _, err := s.SendMail(ctx, in); !errors.Is(err, ErrRetryConflict) {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT client_key FROM mcms_sent_message WHERE id=$1`, res.m.ID).Scan(&in.ClientKey); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSentMessage(ctx, owners, res.m.ID); err != nil {
		t.Fatal(err)
	}
	if got := get().RetryableRecipients; len(got.Bcc) != 0 || len(got.To) != 1 || got.To[0] != "other@example.org" {
		t.Fatal("deleted claim", got)
	}
	if _, err := s.SendMail(ctx, in); !errors.Is(err, ErrDuplicateClientKey) {
		t.Fatal(err)
	}
}

func TestReplacementDropsAliasAuthority(t *testing.T) {
	s := outboundDB(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `CREATE TABLE mcms_inbox_sync(mailbox_id text); CREATE TABLE mcms_inbox_message(mailbox_id text)`); err != nil {
		t.Fatal(err)
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES('d','example.org',true,'[]');
 INSERT INTO mcms_managed_mailbox(address,domain_id,account_id,aliases,description,used_bytes,quota_bytes) VALUES('owner@example.org','d','old','[{"address":"alias@example.org","enabled":true}]','old',10,20)`)
	if err != nil {
		t.Fatal(err)
	}
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"methodResponses":[["x:Account/set",{"created":{"new":{"id":"new-account"}}},"mcms"]]}`))
	}))
	defer mock.Close()
	core, err := domaincore.New(mock.URL, "sync", "test")
	if err != nil {
		t.Fatal(err)
	}
	directory, err := domain.NewDirectory(ctx, s.pool, core, "mx.example.org", "", "sync", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	before, err := directory.ListMailboxRecords(ctx)
	if err != nil {
		t.Fatal(err)
	}
	addr, err := directory.CreateMailbox(ctx, "d", "owner", "fixture-password")
	if err != nil {
		t.Fatal(err)
	}
	after, err := directory.ListMailboxRecords(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rec := after[addr]
	if rec.MailboxUID == before[addr].MailboxUID || rec.AccountID != "new-account" || rec.UsedBytes != 0 || rec.QuotaBytes != 0 || rec.Description != "" || len(rec.Aliases) != 0 {
		t.Fatal(rec)
	}
	in := SendMailInput{MailboxID: addr, MailboxUID: rec.MailboxUID, FromAddress: "alias@example.org", To: []string{"to@example.net"}, Subject: "test"}
	if _, err := s.SendMail(ctx, in); !errors.Is(err, ErrUnauthorizedSender) {
		t.Fatal(err)
	}
}

func TestDailyLimitConcurrentReservations(t *testing.T) {
	s := outboundDBWithConnections(t, 6)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if _, err = s.pool.Exec(ctx, `INSERT INTO mcms_outbound_relay(id,name,host,port,security,daily_limit) VALUES('smtp','quota','127.0.0.1',$1,'plain',2)`, ln.Addr().(*net.TCPAddr).Port); err != nil {
		t.Fatal(err)
	}
	// Serve every connection, so an excess reservation can actually deliver.
	smtpDone := make(chan int, 1)
	go func() {
		delivered := 0
		defer func() { smtpDone <- delivered }()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			err = smtpScript(conn, "PLAIN", []smtpStep{{"MAIL FROM:<owner@example.org>", "250 ok"}, {"RCPT TO:<dest@example.net>", "250 ok"}, {"DATA", "354 send"}, {"QUIT", "221 bye"}}, nil)
			if err != nil {
				t.Error(err)
				return
			}
			delivered++
		}
	}()
	start := make(chan struct{})
	results := make(chan error, 6)
	for range 6 {
		go func() {
			<-start
			m, err := s.SendMail(ctx, SendMailInput{MailboxID: "owner@example.org", MailboxUID: "static:owner@example.org", To: []string{"dest@example.net"}, Subject: "test"})
			if err == nil && m.Status != "sent" {
				err = errors.New("receipt status: " + m.Status)
			}
			results <- err
		}()
	}
	close(start)
	limited := 0
	for range 6 {
		err := <-results
		if errors.Is(err, ErrDailyLimitReached) {
			limited++
		} else if err != nil {
			t.Error(err)
		}
	}
	ln.Close()
	if delivered := <-smtpDone; delivered != 2 || limited != 4 {
		t.Fatalf("delivered=%d limited=%d", delivered, limited)
	}
}

func TestReconcileScrubbedPending(t *testing.T) {
	s := outboundDB(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO mcms_sent_message
		(id, mailbox_id, from_address, deleted_at, pending_until, client_key_hash, request_hash)
		VALUES ('scrubbed', '', '', now(), now() - interval '1 second', 'key-hash', 'request-hash')`)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.ReconcileStalePending(ctx); err != nil || n != 1 {
		t.Fatalf("reconciled %d rows: %v", n, err)
	}
	var ok bool
	err = s.pool.QueryRow(ctx, `SELECT status='unknown' AND pending_until IS NULL AND deleted_at IS NOT NULL
		AND deliveries='[]'::jsonb AND error_message='' AND client_key_hash='key-hash' AND request_hash='request-hash'
		FROM mcms_sent_message WHERE id='scrubbed'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("unexpected scrubbed receipt: ok=%v err=%v", ok, err)
	}
}
