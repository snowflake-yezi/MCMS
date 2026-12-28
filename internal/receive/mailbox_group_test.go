package receive

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"mcms/internal/auth"
	"mcms/internal/domain"
	"mcms/internal/domaincore"
)

func TestMailboxBatchProgressScope(t *testing.T) {
	api := &API{Directory: new(domain.Directory)}
	router := chi.NewRouter()
	api.Register(router)
	login := func(cookie string) string {
		active := sessionFromRecord(auth.SessionRecord{Role: auth.DomainAdmin, DomainGrants: []string{"allowed.test"}, UserID: "user", AuthSource: auth.DBUser, TokenHash: auth.TokenHash(cookie), ExpiresAt: time.Now().Add(time.Hour)})
		api.sessions[sha256.Sum256([]byte(cookie))] = active
		return active.publicKey()
	}
	key := login("primary")
	other := login("other")
	get := func(cookie, session, id, offset string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, adminBatchPath+"/progress?offset="+offset, nil)
		r.Header.Set("Cookie", "mcms_session="+cookie)
		r.Header.Set("X-MCMS-Session-Key", session)
		r.Header.Set("Idempotency-Key", id)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected progress response %d, want %d", w.Code, want)
		}
		if want == 200 {
			var data map[string]int
			if json.Unmarshal(w.Body.Bytes(), &data) != nil || !reflect.DeepEqual(data, map[string]int{"processed": 5, "created": 4, "failed": 1}) {
				t.Fatal("unexpected progress payload")
			}
		} else if want == 204 && w.Body.Len() != 0 {
			t.Fatal("inactive batch exposed progress")
		}
	}
	get("primary", key, testBatchID, "0", 204)
	p := mailboxBatchProgress{sessionKey: key, key: testBatchID, domain: "allowed.test", Processed: 5, Created: 4, Failed: 1}
	api.batchProgress.Store(&p)
	get("primary", key, strings.ToUpper(testBatchID), "0", 200)
	get("primary", "", testBatchID, "0", 409)
	get("primary", key, testBatchID, "1", 400)
	get("primary", key, testBatchID, "50", 204)
	get("primary", key, "b"+testBatchID[1:], "0", 204)
	get("other", other, testBatchID, "0", 204)
	hidden := p
	hidden.domain = "forbidden.test"
	api.batchProgress.Store(&hidden)
	get("primary", key, testBatchID, "0", 204)
}

func TestMailboxGroupOwnership(t *testing.T) {
	pool := openAPITestDB(t)
	dir, _, created, deleted := aliasTestDirectory(t, pool)
	ctx := t.Context()
	target, err := dir.FindDomainByName(ctx, "allowed.test")
	if err != nil {
		t.Fatal(err)
	}
	const existing = "existing@allowed.test"
	original, err := dir.ListMailboxRecords(ctx)
	if err != nil {
		t.Fatal(err)
	}
	inputs := []domaincore.MailboxCreate{{Local: "first", Password: batchPassword()}, {Local: "existing", Password: batchPassword()}, {Local: "last", Password: batchPassword()}}
	checkpoints := 0
	checkpoint := func(ctx context.Context, tx pgx.Tx, results []error) error {
		checkpoints++
		var count int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM mcms_managed_mailbox").Scan(&count); err != nil {
			return err
		}
		if count != 3 || len(results) != 3 || results[0] != nil || !errors.Is(results[1], domaincore.ErrConflict) || results[2] != nil {
			return errors.New("ownership not visible inside receipt transaction")
		}
		return nil
	}
	for round := range 2 {
		results, err := dir.CreateMailboxGroup(ctx, target, inputs, nil, checkpoint)
		if err != nil || len(results) != 3 || created.Load() != 2 || deleted.Load() != 0 || checkpoints != 1 {
			t.Fatalf("round %d: %v created=%d deleted=%d checkpoints=%d", round, err, created.Load(), deleted.Load(), checkpoints)
		}
		for i, result := range results {
			if errors.Is(result, domaincore.ErrConflict) != (round == 1 || i == 1) {
				t.Fatalf("unexpected conflict at %d", i)
			}
		}
	}
	inputs[2].Local = "rollback"
	failure := errors.New("checkpoint failed")
	results, err := dir.CreateMailboxGroup(ctx, target, inputs, nil, func(context.Context, pgx.Tx, []error) error { return failure })
	if !errors.Is(err, failure) || len(results) != 3 || !errors.Is(results[2], domain.ErrCreateNotApplied) || created.Load() != 3 || deleted.Load() != 1 {
		t.Fatalf("expected only the new account to roll back: %v, %v", results, err)
	}
	final, err := dir.ListMailboxRecords(ctx)
	if err != nil || len(final) != 3 || !reflect.DeepEqual(final[existing], original[existing]) || final["rollback@allowed.test"].AccountID != "" {
		t.Fatalf("unexpected ownership change: %v", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE mcms_managed_domain SET allocation_enabled=false WHERE id=$1", target.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := dir.CreateMailboxGroup(ctx, target, inputs, nil, checkpoint); !errors.Is(err, domain.ErrAllocationDisabled) || created.Load() != 3 {
		t.Fatalf("stale allocation authorization: %v", err)
	}
}

type interruptedGroup struct{ calls int }

func (f *interruptedGroup) CreateMailboxGroup(ctx context.Context, _ domain.Entry, items []domaincore.MailboxCreate, _ func(string) bool, save func(context.Context, pgx.Tx, []error) error) ([]error, error) {
	f.calls++
	results := make([]error, len(items))
	results[1] = domaincore.ErrConflict
	if err := save(ctx, nil, results); err != nil {
		return nil, err
	}
	if f.calls == 1 {
		return results, nil
	}
	for i := range results {
		if results[i] == nil {
			results[i] = domain.ErrCreateNotApplied
		}
	}
	return results, errors.New("transaction aborted")
}

func TestMailboxGroupsStopAfterRollback(t *testing.T) {
	receipt := newMailboxBatch(mailboxBatchInput{Domain: "allowed.test", Count: mailboxBatchPage})
	dir := new(interruptedGroup)
	var updates []int
	passwords := receipt.createGroups(t.Context(), dir, domain.Entry{}, nil, nil, func(context.Context, pgx.Tx) error { return nil }, func(done int) {
		if receipt.Created != mailboxGroupSize-1 {
			t.Fatal("provisional successes escaped")
		}
		updates = append(updates, done)
	})
	if dir.calls != 2 || !receipt.Stopped || receipt.canAdvance() || !reflect.DeepEqual(updates, []int{mailboxGroupSize, 2 * mailboxGroupSize}) {
		t.Fatalf("bad stop or progress: calls=%d updates=%v", dir.calls, updates)
	}
	for i, p := range passwords {
		if (p != "") != (i < mailboxGroupSize && i != 1) || i >= 2*mailboxGroupSize && receipt.Results[i].Error != batchStopped {
			t.Fatalf("invalid credential or result at %d", i)
		}
	}
}
