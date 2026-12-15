package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/inbox"
	"mcms/internal/secretbox"
	"mcms/internal/stalwart"
)

func integrationDB(t *testing.T) *Store {
	t.Helper()
	store := unmigratedIntegrationDB(t)
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	return store
}

func unmigratedIntegrationDB(t *testing.T) *Store {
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
	name := pgx.Identifier{"mcms_int_test_" + strings.ToLower(rand.Text()[:10])}.Sanitize()
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer conn.Close(context.Background())
		_, _ = conn.Exec(context.Background(), "DROP SCHEMA "+name+" CASCADE")
	})
	cfg.ConnConfig.RuntimeParams["search_path"] = name
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return New(pool)
}

func TestRuntimeStatsCacheAndSizeTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	s := integrationDB(t)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(ctx, `LOCK TABLE mcms_webhook_subscription IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	_, db, err := s.RuntimeStats(ctx)
	if err != nil || db.LargestTables == nil || ctx.Err() != nil {
		t.Fatal(db, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	before := s.pool.Stat().AcquireCount()
	if _, _, err = s.RuntimeStats(ctx); err != nil || before != s.pool.Stat().AcquireCount() {
		t.Fatal("warm runtime query acquired a connection", err)
	}
	s.runtime.expires = time.Time{}
	if _, db, err = s.RuntimeStats(ctx); err != nil || len(db.LargestTables) == 0 {
		t.Fatal(db, err)
	}
}

func TestWebhookRetention(t *testing.T) {
	ctx := t.Context()
	s := integrationDB(t)
	_, err := s.pool.Exec(ctx, `INSERT INTO mcms_webhook_subscription(id,name,target_url,secret) VALUES ('a','a','https://example.org','x'),('b','b','https://example.org','y');
	INSERT INTO mcms_webhook_delivery(id,subscription_id,event_type,payload,status,created_at,completed_at)
	SELECT s.id||v.status||v.days,s.id,'message.received','{}',v.status,now()-v.days*interval '1 day',now()-v.days*interval '1 day'
	FROM mcms_webhook_subscription s CROSS JOIN (VALUES ('succeeded',40),('failed',39),('failed',30),('succeeded',1),('pending',50),('retrying',50),('delivering',50)) v(status,days)`)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneDeliveries(ctx, 14*24*time.Hour, 2); err != nil || n != 4 {
		t.Fatal(n, err)
	}
	var kept string
	if err := s.pool.QueryRow(ctx, `SELECT string_agg(id,',' ORDER BY id) FROM mcms_webhook_delivery`).Scan(&kept); err != nil || kept != "adelivering50,afailed30,apending50,aretrying50,asucceeded1,bdelivering50,bfailed30,bpending50,bretrying50,bsucceeded1" {
		t.Fatal(kept, err)
	}
}

func TestWebhookShutdownDrain(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	s := integrationDB(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-release }))
	defer server.Close()
	defer close(release)
	defer cancel()
	if _, err := s.pool.Exec(ctx, `INSERT INTO mcms_webhook_subscription(id,name,target_url,allow_private,secret) VALUES ('a','a',$1,true,'x')`, server.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO mcms_webhook_delivery(id,subscription_id,event_type,payload,max_attempts) VALUES ('d','a','message.received','{}',1)`); err != nil {
		t.Fatal(err)
	}
	go s.Run(ctx)
	drain, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	select {
	case <-entered:
	case <-drain.Done():
		t.Fatal(drain.Err())
	}
	cancel()
	if err := s.Wait(drain); err != nil {
		t.Fatal(err)
	}
	var finalized bool
	if err := s.pool.QueryRow(drain, `SELECT status='retrying' AND lease_token='' AND attempts=0 FROM mcms_webhook_delivery WHERE id='d'`).Scan(&finalized); err != nil || !finalized {
		t.Fatal(finalized, err)
	}
	s.pool.Close()
	s.TouchKeyUsed("ignored")
}

func TestWebhookLegacyDeliveryUpgrade(t *testing.T) {
	ctx := t.Context()
	store := unmigratedIntegrationDB(t)
	_, err := store.pool.Exec(ctx, `
CREATE TABLE mcms_webhook_delivery (
    id text PRIMARY KEY, subscription_id text NOT NULL, event_type text NOT NULL,
    mailbox_id text NOT NULL DEFAULT '', email_id text NOT NULL DEFAULT '', payload jsonb NOT NULL,
    status text NOT NULL DEFAULT 'pending', attempts integer NOT NULL DEFAULT 0,
    max_attempts integer NOT NULL DEFAULT 5, next_retry_at timestamptz NOT NULL DEFAULT now(),
    lease_until timestamptz, lease_token text NOT NULL DEFAULT '', last_http_status integer NOT NULL DEFAULT 0,
    last_duration_ms integer NOT NULL DEFAULT 0, last_response text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(), completed_at timestamptz
);
CREATE UNIQUE INDEX mcms_webhook_delivery_event_uidx ON mcms_webhook_delivery(subscription_id,mailbox_id,email_id) WHERE email_id <> '';
INSERT INTO mcms_webhook_delivery(id,subscription_id,event_type,mailbox_id,email_id,payload,status) VALUES
 ('first','sub','message.received','a@test.org','1','{"body":"kept"}','delivered'),
 ('second','sub','message.received','a@test.org','2','{}','retrying')`)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var intact bool
	if err := store.pool.QueryRow(ctx, `SELECT count(*)=2 AND bool_and(mailbox_uid='') AND
		bool_or(id='first' AND status='delivered' AND payload->>'body'='kept') AND bool_or(id='second' AND status='retrying')
		FROM mcms_webhook_delivery`).Scan(&intact); err != nil || !intact {
		t.Fatal(intact, err)
	}
	for i, uid := range []string{"", "owner1", "owner1", "owner2"} {
		tag, err := store.pool.Exec(ctx, `INSERT INTO mcms_webhook_delivery(id,subscription_id,event_type,mailbox_id,mailbox_uid,email_id,payload)
			VALUES(gen_random_uuid()::text,'sub','message.received','a@test.org',$1,'1','{}')
			ON CONFLICT(subscription_id,mailbox_id,mailbox_uid,email_id) WHERE email_id<>'' DO NOTHING`, uid)
		if err != nil || tag.RowsAffected() != int64(i%2) {
			t.Fatalf("uid %q: %v %v", uid, tag, err)
		}
	}
	_, err = store.pool.Exec(ctx, `UPDATE mcms_webhook_delivery SET created_at=now()-interval '90 days';
	INSERT INTO mcms_webhook_delivery(id,subscription_id,event_type,payload,status,created_at)
	SELECT 'history'||i,'sub','message.received','{}','delivered',now()-interval '30 days'+i*interval '1 second' FROM generate_series(1,650) i;
	INSERT INTO mcms_webhook_delivery(id,subscription_id,event_type,payload,status,created_at)
	VALUES ('active','sub','message.received','{}','delivering',now()-interval '90 days')`)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := store.PruneDeliveries(ctx, 14*24*time.Hour, 100); err != nil || n != 551 {
		t.Fatal(n, err)
	}
	if err := store.pool.QueryRow(ctx, `SELECT count(*)=104 AND count(*) FILTER (WHERE status='pending')=2
		AND bool_or(id='second' AND status='retrying') AND bool_or(id='active' AND status='delivering')
		AND count(*) FILTER (WHERE status='delivered' AND id BETWEEN 'history551' AND 'history650')=100
		FROM mcms_webhook_delivery`).Scan(&intact); err != nil || !intact {
		t.Fatal(intact, err)
	}
}

func TestWebhookSecretEncryptionRedactionAndRotation(t *testing.T) {
	store := integrationDB(t)
	ctx := t.Context()

	k1 := bytes.Repeat([]byte{0x41}, 32)
	k2 := bytes.Repeat([]byte{0x42}, 32)
	box1, err := secretbox.New(k1)
	if err != nil {
		t.Fatal(err)
	}
	store.SetSecretBox(box1)
	t.Run("patch filters", func(t *testing.T) {
		sender, subject, empty := "alice", "invoice", ""
		sub, err := store.CreateWebhook(ctx, WebhookInput{Name: "filtered", TargetURL: "https://hooks.example.com/events", FilterSender: &sender, FilterSubject: &subject})
		if err != nil {
			t.Fatal(err)
		}
		renamed, err := store.UpdateWebhook(ctx, sub.ID, WebhookInput{Name: "renamed"})
		if err != nil || renamed.FilterSender != sender || renamed.FilterSubject != subject {
			t.Fatal(renamed, err)
		}
		cleared, err := store.UpdateWebhook(ctx, sub.ID, WebhookInput{FilterSender: &empty, FilterSubject: &empty})
		if err != nil || cleared.FilterSender != "" || cleared.FilterSubject != "" {
			t.Fatal(cleared, err)
		}
	})

	// Insert a legacy plaintext row directly to test EncryptLegacySecrets.
	_, err = store.pool.Exec(ctx, `
		INSERT INTO mcms_webhook_subscription (id, name, target_url, secret)
		VALUES ('wh_legacy', 'Legacy', 'https://hooks.example.com/legacy', 'whsec_plain_legacy_1234')`)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EncryptLegacySecrets(ctx); err != nil {
		t.Fatal(err)
	}
	var rawLegacy string
	if err := store.pool.QueryRow(ctx, `SELECT secret FROM mcms_webhook_subscription WHERE id='wh_legacy'`).Scan(&rawLegacy); err != nil {
		t.Fatal(err)
	}
	if !secretbox.IsEncrypted(rawLegacy) || strings.Contains(rawLegacy, "plain_legacy") {
		t.Fatalf("expected legacy secret encrypted, got %q", rawLegacy)
	}

	// Reject short custom secrets.
	if _, err := store.CreateWebhook(ctx, WebhookInput{Name: "Short", TargetURL: "https://hooks.example.com/s", Secret: "tiny"}); err == nil {
		t.Fatal("expected short custom secret rejected")
	}

	// Create new webhook: returns plaintext once, stores encrypted ciphertext, list redacts plaintext.
	created, err := store.CreateWebhook(ctx, WebhookInput{
		Name:      "Primary Hook",
		TargetURL: "https://hooks.example.com/events",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Secret == "" || !strings.HasPrefix(created.Secret, "whsec_") {
		t.Fatalf("expected one-time plaintext secret, got %+v", created)
	}
	var rawCreated string
	if err := store.pool.QueryRow(ctx, `SELECT secret FROM mcms_webhook_subscription WHERE id=$1`, created.ID).Scan(&rawCreated); err != nil {
		t.Fatal(err)
	}
	if !secretbox.IsEncrypted(rawCreated) || rawCreated == created.Secret {
		t.Fatalf("expected encrypted DB value, got %q", rawCreated)
	}

	listed, err := store.ListWebhooks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, wh := range listed {
		if wh.Secret != "" {
			t.Fatalf("ListWebhooks leaked plaintext secret on %s", wh.ID)
		}
		if !wh.HasSecret || !strings.Contains(wh.SecretPreview, "••••") {
			t.Fatalf("expected masked secret preview on %s, got %+v", wh.ID, wh)
		}
	}

	// Rotate secret: returns new secret once and updates ciphertext.
	rotated, err := store.RotateWebhookSecret(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Secret == "" || rotated.Secret == created.Secret {
		t.Fatalf("expected fresh rotated secret, got %+v", rotated)
	}

	// Routine UpdateWebhook with empty Secret must preserve the rotated secret.
	updated, err := store.UpdateWebhook(ctx, created.ID, WebhookInput{Name: "Renamed Hook"})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Secret != "" || updated.SecretPreview != rotated.SecretPreview {
		t.Fatalf("expected UpdateWebhook to preserve rotated secret, got %+v", updated)
	}

	// Startup with nil box when encrypted secrets exist MUST fail loudly.
	store.SetSecretBox(nil)
	if err := store.EncryptLegacySecrets(ctx); err == nil {
		t.Fatal("expected error when box is nil and encrypted secrets exist")
	}

	// Key rotation re-encrypts rows from k1 -> k2.
	box2, err := secretbox.New(k2, k1)
	if err != nil {
		t.Fatal(err)
	}
	store.SetSecretBox(box2)
	if err := store.EncryptLegacySecrets(ctx); err != nil {
		t.Fatal(err)
	}
	box2Only, err := secretbox.New(k2)
	if err != nil {
		t.Fatal(err)
	}
	store.SetSecretBox(box2Only)
	var rawAfterRotate string
	if err := store.pool.QueryRow(ctx, `SELECT secret FROM mcms_webhook_subscription WHERE id=$1`, created.ID).Scan(&rawAfterRotate); err != nil {
		t.Fatal(err)
	}
	plain, needRotate, err := box2Only.Decrypt(rawAfterRotate)
	if err != nil || needRotate || plain != rotated.Secret {
		t.Fatalf("expected re-encrypted secret under k2, got plain=%q needRotate=%v err=%v", plain, needRotate, err)
	}

	// Legacy private webhook can still be paused via PATCH {"enabled": false}.
	_, err = store.pool.Exec(ctx, `
		INSERT INTO mcms_webhook_subscription (id, name, target_url, secret, allow_private, enabled)
		VALUES ('wh_priv_legacy', 'Legacy LAN', 'http://127.0.0.1:9999/hook', 'whsec_1234567890123456', false, true)`)
	if err != nil {
		t.Fatal(err)
	}
	disabled := false
	paused, err := store.UpdateWebhook(ctx, "wh_priv_legacy", WebhookInput{Enabled: &disabled})
	if err != nil || paused.Enabled {
		t.Fatalf("expected legacy private webhook to allow pausing, got paused=%+v err=%v", paused, err)
	}
}

func TestWebhookOutboxAtomicityUTF8AndLeasedWorkers(t *testing.T) {
	store := integrationDB(t)
	ctx := t.Context()

	box, err := secretbox.New(bytes.Repeat([]byte{0x55}, 32))
	if err != nil {
		t.Fatal(err)
	}
	store.SetSecretBox(box)

	var deliveredCount atomic.Int32
	var receivedSig string
	var receivedTS string
	var receivedBody []byte
	var mu sync.Mutex
	// Return >1000 bytes of multi-byte UTF-8 Chinese text + NUL byte to test safe truncation & PG UTF-8 persistence.
	longUTF8Resp := strings.Repeat("中文响应测试", 250) + "\x00tail"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deliveredCount.Add(1)
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		if id := r.Header.Get("X-MCMS-Delivery"); id == "" || id != r.Header.Get("X-MCMS-Delivery-ID") {
			t.Error("delivery identity missing")
		}
		receivedSig = r.Header.Get("X-MCMS-Signature")
		receivedTS = r.Header.Get("X-MCMS-Timestamp")
		receivedBody = body
		mu.Unlock()
		w.WriteHeader(200)
		_, _ = w.Write([]byte(longUTF8Resp))
	}))
	defer srv.Close()

	// Reject loopback without allowPrivate.
	if _, err := store.CreateWebhook(ctx, WebhookInput{Name: "Blocked", TargetURL: srv.URL}); !errors.Is(err, ErrBlockedWebhookTarget) {
		t.Fatalf("expected SSRF rejection without allowPrivate, got %v", err)
	}
	allow := true
	sub, err := store.CreateWebhook(ctx, WebhookInput{
		Name:         "Local Receiver",
		TargetURL:    srv.URL,
		AllowPrivate: &allow,
	})
	if err != nil {
		t.Fatal(err)
	}

	evt := inbox.NewMessageEvent{
		Item: inbox.Item{
			ID:         "msg-1",
			SyncSeq:    42,
			MailboxID:  "alice@example.org",
			Address:    "alice@example.org",
			From:       "bob@remote.example",
			To:         "alice@example.org",
			Subject:    "Transactional Outbox Test",
			ReceivedAt: time.Now().UTC(),
		},
		BodyText:    "hello\x00body",
		Attachments: []stalwart.Attachment{{BlobID: "b1", Name: "evil\x00.pdf", Type: "application/pdf\x00", Size: 10}},
	}

	// 1. Rolled-back transaction must NOT leave any webhook delivery row.
	sentinel := errors.New("abort tx")
	_ = pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
		if err := store.EnqueueNewMessagesTx(ctx, tx, []inbox.NewMessageEvent{evt}); err != nil {
			return err
		}
		return sentinel
	})
	var count int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM mcms_webhook_delivery`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expected 0 deliveries after rollback, got %d (%v)", count, err)
	}

	// 2. Committed transaction sanitizes NUL bytes in attachment metadata and deduplicates repeat enqueues.
	if err := pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
		if err := store.EnqueueNewMessagesTx(ctx, tx, []inbox.NewMessageEvent{evt}); err != nil {
			return err
		}
		return store.EnqueueNewMessagesTx(ctx, tx, []inbox.NewMessageEvent{evt})
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM mcms_webhook_delivery`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected 1 deduplicated delivery, got %d (%v)", count, err)
	}

	// 3. Concurrent leaseDue workers: ONLY ONE claims the row.
	var wg sync.WaitGroup
	leased := make([][]leasedDelivery, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			items, err := store.leaseDue(ctx, 4)
			if err != nil {
				t.Errorf("leaseDue[%d]: %v", idx, err)
				return
			}
			leased[idx] = items
		}(i)
	}
	wg.Wait()
	allLeased := append(leased[0], leased[1]...)
	if len(allLeased) != 1 || allLeased[0].Token == "" {
		t.Fatalf("expected exactly 1 leased delivery with fencing token, got %+v / %+v", leased[0], leased[1])
	}
	ld := allLeased[0]

	// Replay while delivering must fail with ErrDeliveryInProgress.
	if _, err := store.ReplayDelivery(ctx, ld.ID); !errors.Is(err, ErrDeliveryInProgress) {
		t.Fatalf("expected ErrDeliveryInProgress during active lease, got %v", err)
	}

	// Stale fencing token cannot deliver or overwrite row.
	if _, err := store.deliverLeased(ctx, ld.ID, "wrong-token"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for stale lease token, got %v", err)
	}

	// Deliver with valid fencing token; multi-byte UTF-8 + NUL response MUST persist cleanly.
	res, err := store.deliverLeased(ctx, ld.ID, ld.Token)
	if err != nil || res.Status != "succeeded" || deliveredCount.Load() != 1 {
		t.Fatalf("delivery failed: res=%+v err=%v count=%d", res, err, deliveredCount.Load())
	}
	if !utf8.ValidString(res.LastResponse) || strings.ContainsRune(res.LastResponse, '\x00') || len(res.LastResponse) > 1000 {
		t.Fatalf("expected valid truncated UTF-8 response, got len=%d valid=%v", len(res.LastResponse), utf8.ValidString(res.LastResponse))
	}
	mu.Lock()
	expectedSig := SignPayload(sub.Secret, receivedTS, receivedBody)
	gotSig := receivedSig
	mu.Unlock()
	if gotSig != expectedSig {
		t.Fatalf("signature mismatch: got %q want %q", gotSig, expectedSig)
	}

	// 4. Expired delivering lease increments attempts on reclaim and stops when max_attempts is reached.
	_, err = store.pool.Exec(ctx, `
		UPDATE mcms_webhook_delivery
		SET status = 'delivering', attempts = 4, max_attempts = 5, lease_until = now() - interval '5 seconds', lease_token = 'stale', completed_at = NULL
		WHERE id = $1`, ld.ID)
	if err != nil {
		t.Fatal(err)
	}
	reclaimed, err := store.leaseDue(ctx, 4)
	if err != nil || len(reclaimed) != 0 {
		t.Fatalf("expected exhausted expired lease to transition to failed instead of reclaiming forever, got %+v (%v)", reclaimed, err)
	}
	var finalStatus string
	if err := store.pool.QueryRow(ctx, `SELECT status FROM mcms_webhook_delivery WHERE id=$1`, ld.ID).Scan(&finalStatus); err != nil || finalStatus != "failed" {
		t.Fatalf("expected failed status after exhausted reclaim, got %q (%v)", finalStatus, err)
	}
	// The legacy empty-UID delivery remains; each incarnation gets one delivery.
	for _, uid := range []string{"old", "new", "new", "old"} {
		evt.Item.MailboxUID = uid
		if err := pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
			return store.EnqueueNewMessagesTx(ctx, tx, []inbox.NewMessageEvent{evt})
		}); err != nil {
			t.Fatal(err)
		}
	}
	var intact bool
	if err := store.pool.QueryRow(ctx, `SELECT array_agg(mailbox_uid ORDER BY mailbox_uid) = ARRAY['','new','old'] FROM mcms_webhook_delivery WHERE subscription_id=$1 AND email_id=$2`, sub.ID, evt.Item.ID).Scan(&intact); err != nil || !intact {
		t.Fatalf("incorrect incarnation deduplication: %v", err)
	}
}

func TestCanceledWebhookTestIsTerminal(t *testing.T) {
	s := integrationDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { cancel(); <-release }))
	defer srv.Close()
	defer close(release)
	if _, err := s.pool.Exec(ctx, `INSERT INTO mcms_webhook_subscription(id,name,target_url,allow_private,secret) VALUES ('a','a',$1,true,'x')`, srv.URL); err != nil {
		t.Fatal(err)
	}
	d, err := s.SendTest(ctx, "a")
	if err != nil || ctx.Err() == nil || d.Status != "failed" || d.Attempts != 1 || d.CompletedAt == nil {
		t.Fatal(d, err)
	}
	var done bool
	if err := s.pool.QueryRow(t.Context(), `SELECT status='failed' AND completed_at IS NOT NULL AND attempts=1 AND lease_until IS NULL AND lease_token='' FROM mcms_webhook_delivery WHERE id=$1`, d.ID).Scan(&done); err != nil || !done {
		t.Fatal(done, err)
	}
}
