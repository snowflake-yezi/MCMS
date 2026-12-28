package receive

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"mcms/internal/auth"
	"mcms/internal/domain"
	"mcms/internal/domaincore"
	"mcms/internal/integration"
	"mcms/internal/ops"
)

const (
	adminBatchPath = "/api/v1/admin/mailboxes/batch"
	openBatchPath  = "/open/v1/mailboxes/batch"
	testBatchID    = "a595dcd9-5269-4a9e-8031-fdcad74d9a4c"
	testBatchBody  = `{"domain":"Allowed.TEST.","count":3,"prefix":"x5"}`
)

func batchRequest(t *testing.T, handler http.Handler, ctx context.Context, path, body string, header http.Header, want int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
	req.Header = header.Clone()
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s: got HTTP %d, cache %q, want %d no-store", path, w.Code, w.Header().Get("Cache-Control"), want)
	}
	return w
}

func TestMailboxBatchAuthorizationAndInput(t *testing.T) {
	api := &API{Directory: new(domain.Directory), Integrations: integration.New(nil)}
	router := chi.NewRouter()
	api.Register(router)
	headers := make(http.Header)
	headers.Set("Idempotency-Key", testBatchID)
	post := func(path, body string, want int) {
		t.Helper()
		batchRequest(t, router, t.Context(), path, body, headers, want)
	}
	post(adminBatchPath, testBatchBody, 401)
	post(openBatchPath, testBatchBody, 401)
	const cookie = "batch-test-session"
	active := sessionFromRecord(auth.SessionRecord{Role: auth.Member, AuthSource: auth.DBUser, UserID: "admin",
		TokenHash: auth.TokenHash(cookie), ExpiresAt: time.Now().Add(time.Hour)})
	api.sessions[sha256.Sum256([]byte(cookie))] = active
	headers.Set("Cookie", "mcms_session="+cookie)
	post(adminBatchPath, testBatchBody, 403)
	active.identity.Role = auth.DomainAdmin
	active.identity.DomainGrants = []string{"allowed.test"}
	api.sessions[sha256.Sum256([]byte(cookie))] = active
	post(adminBatchPath, testBatchBody, 409)
	headers.Set("X-MCMS-Session-Key", "stale")
	post(adminBatchPath, testBatchBody, 409)
	headers.Set("X-MCMS-Session-Key", active.publicKey())
	post(adminBatchPath, `{"domain":"FORBIDDEN.test.","count":1}`, 403)
	headers.Set("Content-Type", "text/plain")
	post(adminBatchPath, testBatchBody, 415)
	headers.Del("Content-Type")
	post(adminBatchPath, strings.Repeat(" ", 4096)+testBatchBody, 413)
	for _, invalid := range []string{"null", `""`, "123456789012", "false", `"12345678901"`, `"            "`,
		`"123456789012\n"`, `"123456789012\r"`, `"123456789012\u0000"`, `"` + strings.Repeat("界", 129) + `"`,
		`"abcdefghijkl","sharedPassword":"abcdefghijkl"`} {
		post(adminBatchPath, `{"domain":"allowed.test","count":1,"sharedPassword":`+invalid+`}`, 400)
	}
	for _, size := range []int{12, 128} {
		post(adminBatchPath, `{"domain":"forbidden.test","count":1,"sharedPassword":"`+strings.Repeat("界", size)+`"}`, 403)
	}
	for _, body := range []string{
		"", "null", "[]", "{}", testBatchBody + "{}", `{"count":1}`, `{"domain":"allowed.test"}`,
		`{"domain":"a@allowed.test","count":1}`, `{"domain":"allowed.test","count":0}`,
		`{"domain":"allowed.test","count":5001}`, `{"domain":"allowed.test","count":-1}`,
		`{"domain":"allowed.test","count":1.5}`, `{"domain":"allowed.test","count":"1"}`,
		`{"domain":"allowed.test","count":2,"count":1}`, `{"domain":"allowed.test","count":1,"prefix":null}`,
		`{"domain":"allowed.test","count":1,"password":"fixed"}`, `{"domain":"allowed.test","count":1,"localPart":"fixed"}`,
		`{"domain":"allowed.test","count":1,"localParts":[]}`, `{"domain":"allowed.test","count":1,"localParts":null}`,
		`{"domain":"allowed.test","count":1,"localParts":["a"],"prefix":"x"}`,
		`{"domain":"allowed.test","count":2,"localParts":["a","a"]}`,
		`{"domain":"allowed.test","count":2,"localParts":["a"]}`,
		`{"domain":"allowed.test","count":1,"localParts":["a@other.test"]}`,
		`{"domain":"allowed.test","count":1,"localParts":["a..b"]}`,
		`{"domain":"allowed.test","count":1,"localParts":["a."]}`,
		`{"domain":"allowed.test","count":1,"localParts":["A"]}`,
		`{"domain":"allowed.test","count":1,"localParts":["a"],"localParts":["b"]}`,
		`{"domain":"allowed.test","count":1,"prefix":"12345678901234567"}`,
		`{"domain":"allowed.test","count":1,"prefix":"Ab"}`, `{"domain":"allowed.test","count":1,"prefix":"邮箱"}`,
		`{"domain":"allowed.test","count":1,"prefix":"-1"}`, `{"domain":"allowed.test","count":1,"prefix":"=1"}`,
	} {
		post(adminBatchPath, body, 400)
	}
	for _, keys := range [][]string{nil, {""}, {"unsafe"}, {testBatchID, testBatchID}, {"00000000-0000-0000-0000-000000000000"}, {testBatchID + " "}} {
		headers["Idempotency-Key"] = keys
		post(adminBatchPath, testBatchBody, 400)
	}
	headers.Set("Idempotency-Key", testBatchID)
	key := integration.APIKey{ID: "test", Scopes: []string{"mailboxes:read"}, AllowedDomains: []string{"allowed.test"}}
	open := api.requireScope("mailboxes:write", api.createMailboxBatch(true))
	req := httptest.NewRequest(http.MethodPost, openBatchPath, nil)
	w := httptest.NewRecorder()
	open(w, req.WithContext(context.WithValue(t.Context(), openKeyCtxKey{}, key)))
	if w.Code != 403 {
		t.Fatal("read-only key admitted")
	}
	key.Scopes = []string{"mailboxes:write"}
	batchRequest(t, open, context.WithValue(t.Context(), openKeyCtxKey{}, key), openBatchPath, `{"domain":"forbidden.test","count":5000,"prefix":"1234567890123456"}`, headers, 403)
	post(adminBatchPath, `{"domain":"forbidden.test","count":5000}`, 403)
}

func TestMailboxBatchPageBounds(t *testing.T) {
	for _, query := range []string{"offset=1", "offset=+50", "offset=-50", "offset=050", "offset=50&offset=100", "offset=5000", "offset=0&extra=1", "offset=%zz", "other=0"} {
		if _, ok := mailboxBatchOffset(query, 5000); ok {
			t.Errorf("accepted %q", query)
		}
	}
	for _, total := range []int{1, 50, 51, 500, 4999, 5000} {
		n := 0
		for offset := 0; offset < total; offset += 50 {
			got, ok := mailboxBatchOffset(fmt.Sprintf("offset=%d", offset), total)
			if !ok || got != offset {
				t.Fatalf("invalid offset %d for %d", offset, total)
			}
			n += min(mailboxBatchPage, total-got)
		}
		if n != total {
			t.Fatalf("incorrect result count %d", n)
		}
	}
	page := mailboxBatchReceipt{Results: make([]mailboxBatchItem, mailboxBatchPage)}
	for _, unsafe := range []string{batchStopped, batchInterrupted, batchUnconfirmed} {
		page.Results[49].Error = unsafe
		if page.canAdvance() {
			t.Fatal("uncertain receipt allowed further creation")
		}
	}
}

func TestNamedMailboxBatch(t *testing.T) {
	pool := openAPITestDB(t)
	dir, _, created, _ := aliasTestDirectory(t, pool)
	api := &API{Directory: dir, Integrations: integration.New(pool)}
	if err := api.Integrations.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := api.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	headers := make(http.Header)
	headers.Set("Idempotency-Key", testBatchID)
	key := integration.APIKey{ID: "import-1", AllowedDomains: []string{"allowed.test"}, Scopes: []string{"mailboxes:write"}}
	handler := api.requireScope("mailboxes:write", api.createMailboxBatch(true))
	post := func(body string, want int) *httptest.ResponseRecorder {
		return batchRequest(t, handler, context.WithValue(t.Context(), openKeyCtxKey{}, key), openBatchPath, body, headers, want)
	}
	parts := []string{"albert7732", "alicia.0072", "a_b+c-d"}
	makeBody := func(names []string) string {
		b, err := json.Marshal(map[string]any{"domain": "allowed.test", "count": len(names), "localParts": names})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for i := 3; i < 51; i++ {
		parts = append(parts, fmt.Sprintf("name%04d", i))
	}
	post(makeBody(parts), 400)
	body := makeBody(parts[:50])
	post(strings.Replace(body, "allowed.test", "other.test", 1), 403)
	first := post(body, 200)
	var result struct {
		Results     []struct{ Address, Password string }
		CanContinue bool
	}
	if err := json.Unmarshal(first.Body.Bytes(), &result); err != nil || len(result.Results) != 50 || !result.CanContinue {
		t.Fatalf("invalid explicit batch: %v", err)
	}
	for i, row := range result.Results {
		if row.Address != parts[i]+"@allowed.test" || row.Password == "" {
			t.Fatalf("unexpected explicit name at row %d", i)
		}
	}
	replay := post(body, 200)
	if replay.Header().Get("X-Idempotency-Replayed") != "true" || strings.Contains(replay.Body.String(), "password") {
		t.Fatal("unsafe replay")
	}
	post(strings.Replace(body, "albert7732", "albert7733", 1), 409)
	if created.Load() != 50 {
		t.Fatal("retries created extra accounts")
	}
}

func TestMailboxBatchContinuation(t *testing.T) {
	testMailboxBatchContinuation(t, false)
}

func TestMailboxBatchSharedContinuation(t *testing.T) {
	testMailboxBatchContinuation(t, true)
}

func testMailboxBatchContinuation(t *testing.T, shared bool) {
	pool := openAPITestDB(t)
	ctx := t.Context()
	dir, _, created, _ := aliasTestDirectory(t, pool)
	api := &API{Directory: dir, Integrations: integration.New(pool)}
	if err := api.Integrations.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := api.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	total := 101
	if os.Getenv("MCMS_TEST_LARGE_BATCH") == "1" {
		total = 5000
	}
	body := fmt.Sprintf(`{"domain":"allowed.test","count":%d,"prefix":"bulk"}`, total)
	secret := batchPassword()
	if shared {
		body = strings.TrimSuffix(body, "}") + `,"sharedPassword":"` + secret + `"}`
	}
	headers := make(http.Header)
	headers.Set("Idempotency-Key", testBatchID)
	key := integration.APIKey{ID: "batch-large", AllowedDomains: []string{"allowed.test"}, Scopes: []string{"mailboxes:write"}}
	open := api.requireScope("mailboxes:write", api.createMailboxBatch(true))
	post := func(offset int, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		path := fmt.Sprintf("%s?offset=%d", openBatchPath, offset)
		return batchRequest(t, open, context.WithValue(ctx, openKeyCtxKey{}, key), path, body, headers, want)
	}
	post(50, body, 409)
	seen := make(map[string]bool)
	for offset := 0; offset < total; offset += 50 {
		w := post(offset, body, 200)
		if shared && (!strings.Contains(w.Body.String(), `"passwordMode":"shared"`) || strings.Contains(w.Body.String(), secret) || strings.Contains(w.Body.String(), `"password":`)) {
			t.Fatal("shared password mode missing or secret exposed")
		}
		var got struct {
			Total, Offset, NextOffset, Created, Failed int
			Results                                    []struct{ Address, Password string }
		}
		size := min(50, total-offset)
		next := 0
		if offset+size < total {
			next = offset + size
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Total != total || got.Offset != offset ||
			got.NextOffset != next || got.Created != size || got.Failed != 0 || len(got.Results) != size {
			t.Fatalf("invalid progress at %d: created %d failed %d next %d", offset, got.Created, got.Failed, got.NextOffset)
		}
		for _, row := range got.Results {
			if (row.Password == "") != shared || seen[row.Address] {
				t.Fatal("unexpected credential or duplicate address")
			}
			seen[row.Address] = true
		}
		if offset == 0 {
			post(100, body, 409)
			if shared {
				post(50, strings.Replace(body, secret, batchPassword(), 1), 409)
			}
			post(50, body+" ", 409)
			key.ID = "unrelated"
			post(50, body, 409)
			key.ID = "batch-large"
			key.AllowedDomains = []string{"forbidden.test"}
			post(50, body, 403)
			key.AllowedDomains = []string{"allowed.test"}
			if _, err := dir.UpdateAllocationEnabled(ctx, "dom_allowed", false, nil); err != nil {
				t.Fatal(err)
			}
			post(50, body, 400)
			if _, err := dir.UpdateAllocationEnabled(ctx, "dom_allowed", true, nil); err != nil {
				t.Fatal(err)
			}
		}
		replay := post(offset, body, 200)
		if replay.Header().Get("X-Idempotency-Replayed") != "true" || strings.Contains(replay.Body.String(), `"password":`) || strings.Contains(replay.Body.String(), secret) ||
			!strings.Contains(replay.Body.String(), got.Results[0].Address) {
			t.Fatal("page replay was not stable and masked")
		}
	}
	if int(created.Load()) != total || len(seen) != total {
		t.Fatal("wrong number of accounts")
	}
	var rows, unmasked int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE response_body::text LIKE '%password%')
 FROM mcms_idempotency WHERE key_id=$1`, key.ID).Scan(&rows, &unmasked); err != nil || rows != (total+49)/50 || unmasked != 0 {
		t.Fatalf("unsafe or missing receipts: %d %d %v", rows, unmasked, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE mcms_idempotency SET expires_at=now() WHERE idem_key=$1", testBatchID); err != nil {
		t.Fatal(err)
	}
	post(50, body, 409)
	t.Logf("%d distinct mailboxes in %d bounded requests, including masked retry of every page", total, rows)
}

type testBatchDirectory struct {
	t         *testing.T
	passwords []string
	failures  map[int]error
}

func (dir *testBatchDirectory) CreateMailboxWithOptions(ctx context.Context, id, local, password string, opts domain.CreateMailboxOptions, aliases []domain.AliasInput, allow func(string) bool, before func(context.Context, pgx.Tx, string, []domain.MailboxAlias) error) (domain.MailboxRecord, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 15*time.Second || !opts.Batch || len(aliases) > 0 || id != "d" || !allow("allowed.test") || allow("other.test") {
		dir.t.Fatal("missing timeout, domain binding or batch options")
	}
	dir.passwords = append(dir.passwords, password)
	if err := dir.failures[len(dir.passwords)]; err != nil {
		return domain.MailboxRecord{}, err
	}
	addr := local + "@allowed.test"
	if err := before(ctx, nil, addr, nil); err != nil {
		return domain.MailboxRecord{}, errors.Join(domain.ErrCreateNotApplied, err)
	}
	return domain.MailboxRecord{Address: addr}, nil
}

func TestMailboxBatchShortNames(t *testing.T) {
	if len(batchAlphabet) != 32 {
		t.Fatal("expected 32 symbols for five-bit draws")
	}
	for _, prefix := range []string{"", "qw", "1234567890123456"} {
		b := newMailboxBatch(mailboxBatchInput{Domain: "allowed.test", Count: 5000, Prefix: prefix})
		seen := make(map[string]bool)
		for _, item := range b.Results {
			local, dom, _ := strings.Cut(item.Address, "@")
			suffix, ok := strings.CutPrefix(local, prefix)
			if !ok || dom != "allowed.test" || len(suffix) != 8 || strings.Trim(suffix, batchAlphabet) != "" ||
				!strings.ContainsAny(suffix, "23456789") || !strings.ContainsAny(suffix, "abcdefghijklmnopqrstuvwxyz") || seen[local] {
				t.Fatal("invalid short mailbox name", local)
			}
			seen[local] = true
		}
	}
	draws := []string{"abcd2345", "abcd2345", "abcd6789"}
	in := mailboxBatchInput{Count: 2, Domain: "allowed.test"}
	b := planMailboxBatch(in, func() string {
		value := draws[0]
		draws = draws[1:]
		return value
	})
	if b.Results[0].Address == b.Results[1].Address || len(draws) != 0 {
		t.Fatal("collision was not redrawn")
	}
	// Existing idempotency receipts must not be replaced by fresh addresses.
	b.Results[0].Address = strings.Repeat("a", 26) + "@allowed.test"
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if saved, ok := readMailboxBatchReceipt(integration.IdempotencyReservation{Status: 200, Body: raw}, in); !ok || saved.Results[0] != b.Results[0] {
		t.Fatal("legacy receipt rejected")
	}
}

func TestMailboxBatchSharedPassword(t *testing.T) {
	secret := " " + batchPassword() + " "
	target := domain.Entry{ID: "d", Name: "allowed.test"}
	for _, parts := range [][]string{nil, {"alice01", "bob02", "carol03"}} {
		in := mailboxBatchInput{Domain: target.Name, Count: 3, LocalParts: parts, SharedPassword: &secret}
		dir := &testBatchDirectory{t: t, failures: map[int]error{2: domaincore.ErrConflict}}
		receipt := newMailboxBatch(in)
		got := receipt.create(t.Context(), dir, target, in.SharedPassword, func(string) bool { return true }, func(context.Context, pgx.Tx) error { return nil }, func(int) {})
		if receipt.Created != 2 || receipt.Failed != 1 || receipt.Results[1].Error != batchConflict || len(dir.passwords) != 3 || strings.Join(got, "") != "" {
			t.Fatal("invalid shared credential batch")
		}
		for _, p := range dir.passwords {
			if p != secret {
				t.Fatal("shared credential changed")
			}
		}
		w := httptest.NewRecorder()
		(&API{}).answerMailboxBatch(w, receipt, dir.passwords, 3, 0, in)
		if strings.Contains(w.Body.String(), secret) || strings.Contains(w.Body.String(), `"password":`) {
			t.Fatal("shared credential echoed in response")
		}
	}
}

func TestMailboxBatchExportAndReplay(t *testing.T) {
	in := mailboxBatchInput{Domain: "allowed.test", Prefix: "t123456789012345", Count: 50}
	target := domain.Entry{ID: "d", Name: in.Domain}
	dir := &testBatchDirectory{t: t, failures: map[int]error{2: domaincore.ErrConflict, 5: domaincore.ErrInvalidRequest}}
	receipt := newMailboxBatch(in)
	checkpoints := 0
	check := func(context.Context, pgx.Tx) error {
		checkpoints++
		raw, err := json.Marshal(receipt)
		if err != nil || strings.Contains(string(raw), "password") || strings.Contains(string(raw), dir.passwords[len(dir.passwords)-1]) {
			t.Fatal("unsafe checkpoint")
		}
		if saved, ok := readMailboxBatchReceipt(integration.IdempotencyReservation{Status: 200, Body: raw}, in); !ok || saved.Created != checkpoints {
			t.Fatal("invalid progress receipt")
		}
		return nil
	}
	passwords := receipt.create(t.Context(), dir, target, nil, func(string) bool { return true }, check, func(int) {})
	if receipt.Created != 48 || receipt.Failed != 2 || checkpoints != 48 || len(dir.passwords) != 50 {
		t.Fatal("incorrect partial result")
	}
	api := &API{ExportIMAPHost: "imap.allowed.test", ExportIMAPPort: 993}
	w := httptest.NewRecorder()
	api.answerMailboxBatch(w, receipt, passwords, in.Count, 0, in)
	var first struct {
		Results                   []struct{ Address, Password, Error string }
		Created, Failed, IMAPPort int
		IMAPHost                  string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &first); err != nil || len(first.Results) != 50 || first.Created != 48 || first.Failed != 2 || first.IMAPHost != api.ExportIMAPHost || first.IMAPPort != 993 {
		t.Fatal("missing export data")
	}
	safePassword := regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{31,32}$`)
	safeAddress := regexp.MustCompile(`^t123456789012345[a-z0-9]+@allowed\.test$`)
	seen := map[string]bool{}
	for i, row := range first.Results {
		if !safeAddress.MatchString(row.Address) || seen[row.Address] || row.Address != receipt.Results[i].Address {
			t.Fatal("invalid address")
		}
		seen[row.Address] = true
		if dir.failures[i+1] != nil {
			if row.Error == "" || row.Password != "" {
				t.Fatal("failed item exported credentials")
			}
		} else if row.Error != "" || !safePassword.MatchString(row.Password) || seen[row.Password] || row.Password != dir.passwords[i] {
			t.Fatal("invalid generated password")
		}
		seen[row.Password] = true
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	res := integration.IdempotencyReservation{Status: 200, Body: raw}
	saved, ok := readMailboxBatchReceipt(res, in)
	if !ok {
		t.Fatal("valid receipt rejected")
	}
	for _, host := range []string{"imap.changed.test", ""} {
		api.ExportIMAPHost = host
		w = httptest.NewRecorder()
		api.answerMailboxBatch(w, saved, nil, in.Count, 0, in)
		body := w.Body.String()
		if strings.Contains(body, "password") || !strings.Contains(body, first.Results[0].Address) ||
			strings.Contains(body, "imapHost") != (host != "") || strings.Contains(body, "imapPort") != (host != "") || !strings.Contains(body, host) {
			t.Fatal("unexpected masked replay or IMAP configuration")
		}
	}
	for _, invalid := range []string{
		strings.Replace(string(raw), "allowed.test", "other.test", 1),
		strings.Replace(string(raw), `"address"`, `"password":"unsafe","address"`, 1),
		strings.Replace(string(raw), `"created":48`, `"created":49`, 1),
		strings.Replace(string(raw), first.Results[0].Address, first.Results[1].Address, 1),
		strings.Replace(string(raw), batchConflict, "unsafe", 1),
		string(raw) + "{}",
	} {
		res.Body = []byte(invalid)
		if _, ok := readMailboxBatchReceipt(res, in); ok {
			t.Fatal("accepted invalid or out-of-scope receipt")
		}
	}
}

func TestMailboxBatchStopsSafely(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"allocation", domain.ErrAllocationDisabled, batchStopped},
		{"scope", domain.ErrForbiddenDomain, batchStopped},
		{"unknown", errors.New("unsafe upstream message"), batchUnconfirmed},
		{"checkpoint rollback", nil, batchStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := &testBatchDirectory{t: t, failures: map[int]error{2: tc.err}}
			receipt := newMailboxBatch(mailboxBatchInput{Domain: "allowed.test", Count: 4})
			passwords := receipt.create(t.Context(), dir, domain.Entry{ID: "d", Name: "allowed.test"}, nil, func(string) bool { return true }, func(context.Context, pgx.Tx) error {
				if receipt.Created == 2 {
					return integration.ErrLeaseLost
				}
				return nil
			}, func(int) {})
			if len(dir.passwords) != 2 || receipt.Created != 1 || receipt.Failed != 3 || receipt.Results[1].Error != tc.want || receipt.Results[3].Error != batchStopped || passwords[0] == "" || strings.Join(passwords[1:], "") != "" {
				t.Fatal("unexpected failure or rollback behavior")
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	b := newMailboxBatch(mailboxBatchInput{Domain: "allowed.test", Count: 2})
	b.create(ctx, nil, domain.Entry{}, nil, nil, nil, func(int) {})
	if b.Created != 0 || b.Failed != 2 || b.Results[0].Error != batchStopped || b.Results[1].Error != batchStopped {
		t.Fatal("canceled batch did not stop")
	}
}

func TestMailboxBatchPersistence(t *testing.T) {
	pool := openAPITestDB(t)
	ctx := t.Context()
	dir, _, created, _ := aliasTestDirectory(t, pool)
	api := &API{Directory: dir, Integrations: integration.New(pool), Ops: ops.New(pool), ExportIMAPHost: "imap.allowed.test", ExportIMAPPort: 993}
	t.Cleanup(func() {
		drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := api.Close(drain); err != nil {
			t.Error(err)
		}
	})
	if err := api.Integrations.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := api.Ops.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.Register(router)
	headers := make(http.Header)
	headers.Set("Idempotency-Key", testBatchID)
	admin := func(user, cookie string, grants []string, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		active := sessionFromRecord(auth.SessionRecord{Role: auth.DomainAdmin, DomainGrants: grants, UserID: user, AuthSource: auth.DBUser,
			Username: user, TokenHash: auth.TokenHash(cookie), ExpiresAt: time.Now().Add(time.Hour)})
		api.sessions[sha256.Sum256([]byte(cookie))] = active
		h := headers.Clone()
		h.Set("Cookie", "mcms_session="+cookie)
		h.Set("X-MCMS-Session-Key", active.publicKey())
		return batchRequest(t, router, ctx, adminBatchPath, body, h, want)
	}
	open := api.requireScope("mailboxes:write", api.createMailboxBatch(true))
	postOpen := func(allowed []string, want int) *httptest.ResponseRecorder {
		t.Helper()
		key := integration.APIKey{ID: "batch-test", Name: "batch", Scopes: []string{"mailboxes:write"}, AllowedDomains: allowed}
		return batchRequest(t, open, context.WithValue(ctx, openKeyCtxKey{}, key), openBatchPath, testBatchBody, headers, want)
	}
	allowed := []string{"allowed.test"}
	forbidden := []string{"forbidden.test"}
	first := admin("one", "s1", allowed, testBatchBody, 200)
	var live struct {
		Results []struct{ Address, Password string }
		Created int
	}
	if err := json.Unmarshal(first.Body.Bytes(), &live); err != nil || live.Created != 3 || len(live.Results) != 3 || live.Results[0].Password == "" {
		t.Fatal("missing initial export")
	}
	if _, err := dir.UpdateAllocationEnabled(ctx, "dom_allowed", false, nil); err != nil {
		t.Fatal(err)
	}
	admin("one", "s2", allowed, strings.Replace(testBatchBody, "x5", "z", 1), 409)
	admin("one", "s2", nil, testBatchBody, 403)
	replay := admin("one", "s2", allowed, testBatchBody, 200)
	if replay.Header().Get("X-Idempotency-Replayed") != "true" || strings.Contains(replay.Body.String(), "password") ||
		!strings.Contains(replay.Body.String(), live.Results[0].Address) || !strings.Contains(replay.Body.String(), api.ExportIMAPHost) {
		t.Fatal("admin replay was not scoped and masked")
	}
	postOpen(allowed, 400)
	if _, err := dir.UpdateAllocationEnabled(ctx, "dom_allowed", true, nil); err != nil {
		t.Fatal(err)
	}
	admin("two", "s3", allowed, testBatchBody, 200)
	postOpen(allowed, 200)
	postOpen(forbidden, 403)
	again := postOpen(allowed, 200)
	if created.Load() != 9 || again.Header().Get("X-Idempotency-Replayed") != "true" || strings.Contains(again.Body.String(), "password") {
		t.Fatal("incorrect principal isolation or replay")
	}
	secret := batchPassword()
	named := `{"domain":"allowed.test","count":2,"localParts":["alpha.01","beta.02"],"sharedPassword":"` + secret + `"}`
	for _, replay := range []bool{false, true} {
		w := admin("shared", "s4", allowed, named, 200)
		if (w.Header().Get("X-Idempotency-Replayed") == "true") != replay || !strings.Contains(w.Body.String(), `"passwordMode":"shared"`) ||
			strings.Contains(w.Body.String(), secret) || strings.Contains(w.Body.String(), `"password":`) {
			t.Fatal("unsafe shared credential acknowledgement")
		}
	}
	admin("shared", "s4", allowed, strings.Replace(named, secret, batchPassword(), 1), 409)
	if created.Load() != 11 {
		t.Fatal("shared credential replay recreated accounts")
	}
	var receipts, audits, keyCount int
	var stored string
	if err := pool.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM mcms_idempotency WHERE state='completed' AND status_code=200),
 (SELECT count(*) FROM mcms_audit_log WHERE action IN ('mailbox.batch.create','open.mailbox.batch.create') AND status='ok'),
 (SELECT count(*) FROM mcms_api_key),
 (SELECT string_agg(response_body::text,'') FROM mcms_idempotency) || (SELECT string_agg(metadata::text,'') FROM mcms_audit_log)`).Scan(&receipts, &audits, &keyCount, &stored); err != nil {
		t.Fatal(err)
	}
	if receipts != 4 || audits != 7 || keyCount != 0 || strings.Contains(strings.ToLower(stored), "password") || strings.Contains(stored, live.Results[0].Password) || strings.Contains(stored, secret) {
		t.Fatal("unexpected persistent receipt, audit or API key")
	}
}
