package receive

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"mcms/docs"
	"mcms/internal/auth"
	"mcms/internal/ops"
	"mcms/internal/receiveconfig"
	"mcms/internal/stalwart"
	"mcms/internal/testpg"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"io"
	"mcms/internal/domain"
	"mcms/internal/domaincore"
	"mcms/internal/inbox"
	"mcms/internal/integration"
)

func openAPITestDB(t *testing.T) *pgxpool.Pool {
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
	name := pgx.Identifier{"mcms_openapi_test_" + strings.ToLower(rand.Text()[:10])}.Sanitize()
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer conn.Close(context.Background())
		_, _ = conn.Exec(context.Background(), "DROP SCHEMA "+name+" CASCADE")
	})
	cfg.ConnConfig.RuntimeParams["search_path"] = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func aliasTestDirectory(t *testing.T, pool *pgxpool.Pool) (*domain.Directory, *atomic.Bool, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	ctx := t.Context()
	failSetAliases := new(atomic.Bool)
	createdAccounts := new(atomic.Int32)
	deletedAccounts := new(atomic.Int32)
	liveAccounts := map[string]map[string]any{
		"legacy": {
			"id": "legacy", "@type": "User", "domainId": "dom_allowed",
			"emailAddress": "legacy@allowed.test",
			"aliases":      map[string]any{"x": map[string]any{"name": "private", "domainId": "dom_forbidden"}},
		},
		"acct_existing": {"id": "acct_existing", "@type": "User", "domainId": "dom_allowed", "emailAddress": "existing@allowed.test", "aliases": map[string]any{"k": map[string]any{"name": "keep", "domainId": "dom_forbidden", "enable": true}}},
		"acct_stale_live": {
			"id": "acct_stale_live", "@type": "User", "domainId": "dom_allowed",
			"emailAddress": "stale@allowed.test",
			"aliases":      map[string]any{"y": map[string]any{"name": "unreconciled", "domainId": "dom_forbidden"}},
		},
	}

	var liveAccountsMu sync.Mutex
	mockStalwart := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			MethodCalls [][3]json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.MethodCalls) != 1 {
			t.Errorf("invalid stalwart call: %v", err)
			w.WriteHeader(400)
			return
		}
		var method string
		_ = json.Unmarshal(in.MethodCalls[0][0], &method)
		var args map[string]any
		_ = json.Unmarshal(in.MethodCalls[0][1], &args)

		liveAccountsMu.Lock()
		defer liveAccountsMu.Unlock()
		var result string
		switch method {
		case "x:Account/query":
			ids := make([]string, 0, len(liveAccounts))
			for id := range liveAccounts {
				ids = append(ids, id)
			}
			raw, _ := json.Marshal(map[string]any{"ids": ids, "total": len(ids)})
			result = string(raw)
		case "x:Account/get":
			list := make([]map[string]any, 0, len(liveAccounts))
			for _, acct := range liveAccounts {
				list = append(list, acct)
			}
			raw, _ := json.Marshal(map[string]any{"list": list, "state": "accounts-v1"})
			result = string(raw)
		case "x:Account/set":
			if createMap, ok := args["create"].(map[string]any); ok && len(createMap) > 0 {
				createdObj := map[string]any{}
				for k, v := range createMap {
					n := createdAccounts.Add(1)
					id := fmt.Sprintf("acct_%d", n)
					createdObj[k] = map[string]any{"id": id}
					if m, ok := v.(map[string]any); ok {
						email, _ := m["emailAddress"].(string)
						if email == "" {
							if name, _ := m["name"].(string); name != "" {
								email = name + "@allowed.test"
							}
						}
						acct := map[string]any{"id": id, "@type": "User", "domainId": m["domainId"], "emailAddress": email}
						liveAccounts[id] = acct
					}
				}
				raw, _ := json.Marshal(map[string]any{"created": createdObj})
				result = string(raw)
			} else if destroyList, ok := args["destroy"].([]any); ok && len(destroyList) > 0 {
				deletedAccounts.Add(int32(len(destroyList)))
				for _, v := range destroyList {
					delete(liveAccounts, v.(string))
				}
				raw, _ := json.Marshal(map[string]any{"destroyed": destroyList})
				result = string(raw)
			} else if updateMap, ok := args["update"].(map[string]any); ok && len(updateMap) > 0 {
				if failSetAliases.Load() {
					notUpdated := map[string]any{}
					for k := range updateMap {
						notUpdated[k] = map[string]any{"type": "invalidProperties", "description": "alias rejected"}
					}
					raw, _ := json.Marshal(map[string]any{"notUpdated": notUpdated})
					result = string(raw)
				} else {
					updated := map[string]any{}
					for k := range updateMap {
						updated[k] = nil
					}
					raw, _ := json.Marshal(map[string]any{"updated": updated})
					result = string(raw)
				}
			}
		default:
			t.Errorf("unexpected stalwart method %s", method)
			w.WriteHeader(500)
			return
		}
		fmt.Fprintf(w, `{"methodResponses":[[%q,%s,"mcms"]]}`, method, result)
	}))
	t.Cleanup(mockStalwart.Close)

	core, err := domaincore.New(mockStalwart.URL, "sync", "secret")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := domain.NewDirectory(ctx, pool, core, "mx.example.org", "", "sync", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Seed two managed domains: allowed.test and forbidden.test + inbox tables for clearIndex.
	_, err = pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS mcms_inbox_sync (mailbox_id text PRIMARY KEY);
		CREATE TABLE IF NOT EXISTS mcms_inbox_message (mailbox_id text NOT NULL);
		INSERT INTO mcms_managed_domain (id, name, enabled, records) VALUES
			('dom_allowed', 'allowed.test', true, '[]'),
			('dom_forbidden', 'forbidden.test', true, '[]');
		INSERT INTO mcms_managed_mailbox (address, domain_id, account_id, aliases) VALUES
			('existing@allowed.test', 'dom_allowed', 'acct_existing',
			 '[{"address":"keep@forbidden.test","localPart":"keep","domainId":"dom_forbidden","domainName":"forbidden.test","enabled":true,"description":""}]'::jsonb)`)
	if err != nil {
		t.Fatal(err)
	}

	return dir, failSetAliases, createdAccounts, deletedAccounts
}

func TestOpenAPIAliasDomainScopeAndIdempotencyRedaction(t *testing.T) {
	pool := openAPITestDB(t)
	ctx := t.Context()

	integrations := integration.New(pool)
	if err := integrations.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	dir, failSetAliases, createdAccounts, deletedAccounts := aliasTestDirectory(t, pool)
	scopedKey, err := integrations.CreateKey(ctx, integration.CreateKeyInput{
		Name:           "Scoped Key",
		Scopes:         []string{"mailboxes:write", "mailboxes:read"},
		AllowedDomains: []string{"allowed.test"},
	})
	if err != nil {
		t.Fatal(err)
	}

	api := &API{Directory: dir, Integrations: integrations, Ops: ops.New(pool)}
	if err := api.Ops.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.registerOpenAPI(router)

	doReq := func(method, path string, body any, idemKey string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+scopedKey.Token)
		req.Header.Set("Content-Type", "application/json")
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Out-of-scope alias by domain name on create MUST return 403 and NOT call Stalwart.
	rec := doReq("POST", "/open/v1/mailboxes", map[string]any{
		"domain":               "allowed.test",
		"localPart":            "alice",
		"autoGeneratePassword": true,
		"aliases":              []map[string]any{{"localPart": "leak", "domain": "forbidden.test"}},
	}, "")
	if rec.Code != 403 || createdAccounts.Load() != 0 {
		t.Fatalf("expected 403 and 0 Stalwart accounts, got %d (%s), created=%d", rec.Code, rec.Body.String(), createdAccounts.Load())
	}

	// 2. Out-of-scope alias by domainId on create MUST return 403 and NOT call Stalwart.
	rec = doReq("POST", "/open/v1/mailboxes", map[string]any{
		"domain":               "allowed.test",
		"localPart":            "alice",
		"autoGeneratePassword": true,
		"aliases":              []map[string]any{{"localPart": "leak", "domainId": "dom_forbidden"}},
	}, "")
	if rec.Code != 403 || createdAccounts.Load() != 0 {
		t.Fatalf("expected 403 by domainId, got %d (%s), created=%d", rec.Code, rec.Body.String(), createdAccounts.Load())
	}

	// 3. PUT aliases attempting to drop an existing out-of-scope alias MUST return 403.
	rec = doReq("PUT", "/open/v1/mailboxes/existing@allowed.test/aliases", map[string]any{
		"aliases": []map[string]any{{"localPart": "ok", "domain": "allowed.test"}},
	}, "")
	if rec.Code != 403 {
		t.Fatalf("expected 403 when dropping out-of-scope alias, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 4. PUT aliases preserving existing out-of-scope alias while adding in-scope alias succeeds.
	rec = doReq("PUT", "/open/v1/mailboxes/existing@allowed.test/aliases", map[string]any{
		"aliases": []map[string]any{
			{"localPart": "keep", "domainId": "dom_forbidden"},
			{"localPart": "sales", "domain": "allowed.test"},
		},
	}, "")
	if rec.Code != 200 {
		t.Fatalf("expected 200 preserving out-of-scope alias, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 5. Alias failure during create MUST NOT be swallowed and MUST roll back the created Stalwart account.
	failSetAliases.Store(true)
	rec = doReq("POST", "/open/v1/mailboxes", map[string]any{
		"domain":               "allowed.test",
		"localPart":            "rollbackme",
		"autoGeneratePassword": true,
		"aliases":              []map[string]any{{"localPart": "alias1", "domain": "allowed.test"}},
	}, "")
	failSetAliases.Store(false)
	if rec.Code < 400 || deletedAccounts.Load() != 1 {
		t.Fatalf("expected error + rollback delete, got code=%d body=%s deleted=%d", rec.Code, rec.Body.String(), deletedAccounts.Load())
	}

	// 6. Auto-generated password returned once on 201, NEVER stored in mcms_idempotency or returned on replay.
	rec = doReq("POST", "/open/v1/mailboxes", map[string]any{
		"domain":               "allowed.test",
		"localPart":            "bob",
		"autoGeneratePassword": true,
		"aliases":              []map[string]any{{"localPart": "support", "domain": "allowed.test"}},
	}, "idem-bob-1")
	if rec.Code != 201 {
		t.Fatalf("expected 201 create, got %d (%s)", rec.Code, rec.Body.String())
	}
	var firstResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &firstResp); err != nil {
		t.Fatal(err)
	}
	if _, ok := firstResp["connection"]; ok {
		t.Fatal("advertised endpoints without configuration")
	}
	pass, _ := firstResp["password"].(string)
	if len(pass) < 12 {
		t.Fatalf("expected generated password on initial 201, got %+v", firstResp)
	}

	// Check DB row has NO plaintext password.
	var storedBody string
	if err := pool.QueryRow(ctx, `SELECT response_body::text FROM mcms_idempotency WHERE idem_key='idem-bob-1'`).Scan(&storedBody); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(storedBody, pass) || strings.Contains(storedBody, `"password"`) {
		t.Fatalf("mcms_idempotency leaked plaintext password: %s", storedBody)
	}

	// Replay returns 201 with X-Idempotency-Replayed and NO password field.
	mismatch := doReq("POST", "/open/v1/mailboxes", map[string]any{
		"domain":               "allowed.test",
		"localPart":            "bob",
		"autoGeneratePassword": true,
	}, "idem-bob-1")
	if mismatch.Code != 409 {
		t.Fatalf("expected fingerprint conflict, got %d", mismatch.Code)
	}
	replay := doReq("POST", "/open/v1/mailboxes", map[string]any{"domain": "allowed.test", "localPart": "bob", "autoGeneratePassword": true, "aliases": []map[string]any{{"localPart": "support", "domain": "allowed.test"}}}, "idem-bob-1")
	if replay.Code != 201 || replay.Header().Get("X-Idempotency-Replayed") != "true" {
		t.Fatalf("expected replayed 201, got %d headers=%v", replay.Code, replay.Header())
	}
	if strings.Contains(replay.Body.String(), pass) || strings.Contains(replay.Body.String(), `"password"`) {
		t.Fatalf("replayed response leaked password: %s", replay.Body.String())
	}
	t.Run("concurrent mailbox creation replays one result", func(t *testing.T) {
		api.openRates = openRateLimiter{}
		before := createdAccounts.Load()
		start := make(chan struct{})
		results := make(chan *httptest.ResponseRecorder, 5)
		input := map[string]string{"domain": "allowed.test", "localPart": "race", "password": "fixture-password"}
		for range 5 {
			go func() { <-start; results <- doReq("POST", "/open/v1/mailboxes", input, "race") }()
		}
		close(start)
		var originalBody string
		var successes []string
		originals := 0
		for range 5 {
			r := <-results
			switch r.Code {
			case 409:
				if r.Header().Get("Retry-After") == "" {
					t.Errorf("unexpected conflict: %s", r.Body)
				}
			case 201:
				successes = append(successes, r.Body.String())
				if r.Header().Get("X-Idempotency-Replayed") == "" {
					originals++
					originalBody = r.Body.String()
				}
			default:
				t.Errorf("unexpected response: %d %s", r.Code, r.Body)
			}
		}
		if originals != 1 || createdAccounts.Load() != before+1 {
			t.Fatalf("originals=%d creations=%d", originals, createdAccounts.Load()-before)
		}
		retry := doReq("POST", "/open/v1/mailboxes", input, "race")
		if retry.Code != http.StatusCreated || retry.Header().Get("X-Idempotency-Replayed") != "true" {
			t.Fatalf("expected replayed 201, got %d headers=%v", retry.Code, retry.Header())
		}
		if got := createdAccounts.Load() - before; got != 1 {
			t.Fatalf("expected one Stalwart creation after retry, got %d", got)
		}
		for _, body := range append(successes, retry.Body.String()) {
			if body != originalBody {
				t.Fatalf("replay differs: %q vs original %q", body, originalBody)
			}
		}
	})
	t.Run("delete checks stored and live aliases", func(t *testing.T) {
		api.openRates = openRateLimiter{}
		if _, err := pool.Exec(ctx, `INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES('legacy@allowed.test','dom_allowed',''),('stale@allowed.test','dom_allowed','acct_stale_live')`); err != nil {
			t.Fatal(err)
		}
		before := deletedAccounts.Load()
		for _, address := range []string{"existing@allowed.test", "legacy@allowed.test", "stale@allowed.test"} {
			for _, test := range []struct {
				method, path string
				body         any
			}{{"PATCH", "/password", map[string]string{"password": "updated-password"}}, {"PUT", "/aliases", map[string]any{"aliases": []any{}}}} {
				resp := doReq(test.method, "/open/v1/mailboxes/"+address+test.path, test.body, "")
				if resp.Code != 403 {
					t.Fatal(address, test.method, resp.Code, resp.Body.String())
				}
			}
			w := doReq("DELETE", "/open/v1/mailboxes/"+address, nil, "")
			if w.Code != 403 || deletedAccounts.Load() != before {
				t.Fatal(address, w.Code, w.Body.String())
			}
		}
	})
	t.Run("failed completion rolls back mailbox and releases reservation", func(t *testing.T) {
		api.openRates = openRateLimiter{}
		input := map[string]any{"domain": "allowed.test", "localPart": "atomic", "autoGeneratePassword": true}
		if _, err := pool.Exec(ctx, `ALTER TABLE mcms_idempotency ADD CONSTRAINT fail_receipt CHECK (idem_key<>'atomic' OR state<>'completed')`); err != nil {
			t.Fatal(err)
		}
		before := deletedAccounts.Load()
		w := doReq("POST", "/open/v1/mailboxes", input, "atomic")
		if w.Code != 502 || deletedAccounts.Load() != before+1 {
			t.Fatal(w.Code, w.Body.String())
		}
		var rolledBack bool
		if err := pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM mcms_managed_mailbox WHERE address='atomic@allowed.test') AND NOT EXISTS(SELECT FROM mcms_idempotency WHERE idem_key='atomic')`).Scan(&rolledBack); err != nil || !rolledBack {
			t.Fatal(rolledBack, err)
		}
		if _, err := pool.Exec(ctx, `ALTER TABLE mcms_idempotency DROP CONSTRAINT fail_receipt`); err != nil {
			t.Fatal(err)
		}
		api.PublicIMAPHost, api.PublicIMAPPort = "imap.allowed.test", 1993
		api.PublicSMTPHost, api.PublicSMTPSSLPort, api.PublicSMTPStartTLSPort = "smtp.allowed.test", 1465, 1587
		api.PublicJMAPURL = "https://jmap.allowed.test/session"
		if w = doReq("POST", "/open/v1/mailboxes", input, "atomic"); w.Code != 201 || !strings.Contains(w.Body.String(), `"password":`) {
			t.Fatal(w.Code)
		}
		var body struct{ Connection json.RawMessage }
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		want := `{"imap":{"host":"imap.allowed.test","port":1993,"security":"TLS"},"jmap":{"url":"https://jmap.allowed.test/session"},"smtp":{"host":"smtp.allowed.test","sslPort":1465,"starttlsPort":1587}}`
		if string(body.Connection) != want {
			t.Fatalf("public endpoints = %s", body.Connection)
		}
	})
	t.Run("partial deletion is audited", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `CREATE FUNCTION reject_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture';END $$;CREATE TRIGGER reject_delete BEFORE DELETE ON mcms_managed_mailbox FOR EACH ROW EXECUTE FUNCTION reject_delete()`); err != nil {
			t.Fatal(err)
		}
		w := doReq("DELETE", "/open/v1/mailboxes/atomic@allowed.test", nil, "")
		if w.Code != 502 {
			t.Fatal(w.Code)
		}
		var audited bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mcms_audit_log WHERE action='open.mailbox.delete' AND resource_id='atomic@allowed.test' AND status='partial') AND EXISTS(SELECT FROM mcms_audit_log WHERE action='open.mailbox.delete' AND status='error')`).Scan(&audited); err != nil || !audited {
			t.Fatal(audited, err)
		}
	})
}

func TestSentHistoryAdmission(t *testing.T) {
	ctx := t.Context()
	pool := openAPITestDB(t)
	dir, err := domain.NewDirectory(ctx, pool, nil, "mx.a.test", "", "svc@a.test", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	api := API{Directory: dir, Store: inbox.New(pool), Ops: ops.New(pool), Integrations: integration.New(pool), Clients: map[string]clientEntry{}}
	for _, migrate := range []func(context.Context) error{api.Store.Migrate, api.Ops.Migrate, api.Integrations.Migrate} {
		if err := migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	_, err = pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES('a','a.test',true,'[]');
 INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES ('pending@a.test','a','');
 INSERT INTO mcms_static_mailbox(address,account_id) VALUES ('svc@a.test','svc'),('removed@a.test','removed'),('visible@a.test','visible'),('stale@a.test','stale');
 INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,status)
 SELECT account_id,address,mailbox_uid,address,'sent' FROM mcms_static_mailbox UNION ALL
 SELECT 'pending',address,mailbox_uid,address,'sent' FROM mcms_managed_mailbox`)
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"svc@a.test", "visible@a.test"} {
		var uid string
		if err := pool.QueryRow(ctx, `SELECT mailbox_uid FROM mcms_static_mailbox WHERE address=$1`, addr).Scan(&uid); err != nil {
			t.Fatal(err)
		}
		api.Clients[addr] = clientEntry{uid: uid, static: true}
	}
	api.Clients["stale@a.test"] = clientEntry{uid: "old", static: true}
	key, err := api.Integrations.CreateKey(ctx, integration.CreateKeyInput{Name: "reader", Scopes: []string{"messages:read"}})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.Register(router)
	installTestSession(&api, "admin", sessionFromRecord(auth.SessionRecord{AuthSource: auth.DBUser, Role: auth.SuperAdmin, UserID: "admin", ExpiresAt: time.Now().Add(time.Hour)}))
	for _, prefix := range []string{"/open/v1/sent", "/api/v1/sent"} {
		get := func(suffix string, status int) string {
			t.Helper()
			r := httptest.NewRequest("GET", prefix+suffix, nil)
			if strings.HasPrefix(prefix, "/open") {
				r.Header.Set("Authorization", "Bearer "+key.Token)
			} else {
				r.AddCookie(&http.Cookie{Name: "mcms_session", Value: "admin"})
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != status {
				t.Fatal(prefix, suffix, w.Code, w.Body)
			}
			return w.Body.String()
		}
		var page ops.SentListResult
		if err := json.Unmarshal([]byte(get("", 200)), &page); err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != "visible" {
			t.Fatal(page, err)
		}
		get("/visible", 200)
		for _, id := range []string{"svc", "pending", "removed", "stale"} {
			get("/"+id, 404)
		}
		get("?mailbox=svc@a.test", 404)
		if prefix == "/api/v1/sent" && !strings.Contains(get("/count", 200), `"total":1`) {
			t.Fatal("count diverged")
		}
	}
}

func acceptAliasMail(t *testing.T, conn net.Conn, from string) {
	t.Helper()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	rd := textproto.NewReader(bufio.NewReader(conn))
	fmt.Fprint(conn, "220 ready\r\n")
	for _, step := range [][2]string{{"EHLO ", "250 hello"}, {"MAIL FROM:<" + from + ">", "250 ok"}, {"RCPT TO:<to@other.test>", "250 ok"}, {"DATA", "354 send"}, {"QUIT", "221 bye"}} {
		line, err := rd.ReadLine()
		if err != nil || !strings.HasPrefix(line, step[0]) {
			t.Fatalf("%q: %v", line, err)
		}
		fmt.Fprint(conn, step[1]+"\r\n")
		if step[0] == "DATA" {
			if _, err := rd.ReadDotBytes(); err != nil {
				t.Fatal(err)
			}
			fmt.Fprint(conn, "250 accepted\r\n")
		}
	}
}

func TestOpenSendAndScopedHistory(t *testing.T) {
	pool := openAPITestDB(t)
	ctx := t.Context()
	dir, err := domain.NewDirectory(ctx, pool, nil, "mx.allowed.test", "", "sync", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	api := API{Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: "me@allowed.test"}, {Address: "me@other.test"}}}, Directory: dir, Ops: ops.New(pool), Integrations: integration.New(pool)}
	if err := api.Ops.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := api.Integrations.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.registerOpenAPI(router)
	key := func(scope, domain string) integration.CreatedAPIKey {
		t.Helper()
		k, err := api.Integrations.CreateKey(ctx, integration.CreateKeyInput{Name: "test", Scopes: []string{scope}, AllowedDomains: []string{domain}})
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	sender, reader, foreign := key("messages:send", "allowed.test"), key("messages:read", "allowed.test"), key("messages:read", "other.test")
	req := func(k integration.CreatedAPIKey, method, path, body, idem string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/open/v1"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+k.Token)
		r.Header.Set("Content-Type", "application/json")
		if idem != "" {
			r.Header.Set("Idempotency-Key", idem)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES('a','allowed.test',true,'[]');INSERT INTO mcms_managed_mailbox(address,domain_id,account_id,aliases) VALUES('me@allowed.test','a','acct','[{"address":"alias@allowed.test","enabled":true},{"address":"alias@other.test","enabled":true}]')`)
	exec(`INSERT INTO mcms_outbound_relay(id,name,host,port,security) VALUES('smtp','test','127.0.0.1',$1,'plain')`, ln.Addr().(*net.TCPAddr).Port)
	const path = "/messages/send"
	const body = `{"fromMailbox":"me@allowed.test","fromAddress":"alias@allowed.test","to":["to@other.test"],"subject":"hello"}`
	for _, tc := range []struct {
		k      integration.CreatedAPIKey
		body   string
		status int
	}{{reader, body, 403}, {sender, strings.Replace(body, "me@allowed.test", "me@other.test", 1), 403}, {sender, strings.Replace(body, "alias@allowed.test", "alias@other.test", 1), 403}, {sender, strings.Replace(body, "alias@allowed.test", "fake@allowed.test", 1), 403}, {sender, `{"fromMailbox":"me@allowed.test","relayId":"smtp"}`, 403}, {sender, `{"fromMailbox":"me@allowed.test"}`, 400}} {
		if w := req(tc.k, "POST", path, tc.body, "delivery"); w.Code != tc.status {
			t.Fatalf("%s: %d %s", tc.body, w.Code, w.Body.String())
		}
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- req(sender, "POST", path, body, "delivery") }()
	ln.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		select {
		case w := <-done:
			t.Fatalf("send: %d %s", w.Code, w.Body.String())
		default:
			t.Fatal(err)
		}
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if w := req(sender, "POST", path, body, "delivery"); w.Code != 409 || w.Header().Get("Retry-After") != "2" {
		t.Fatalf("concurrent send: %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	acceptAliasMail(t, conn, "alias@allowed.test")
	w := <-done
	var data struct{ Message ops.SentMessage }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Message.Status != "sent" {
		t.Fatal(w.Code, w.Body.String())
	}
	id := data.Message.ID
	if w := req(sender, "POST", path, body, "delivery"); w.Code != 200 || w.Header().Get("X-Idempotency-Replayed") != "true" {
		t.Fatal(w.Code, w.Body.String())
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mcms_sent_message WHERE client_key=$1`, "open:"+sender.ID+":delivery").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mcms_audit_log WHERE actor_type='open_api' AND actor=$1 AND action='open.message.send' AND resource_id=$2 AND status='ok'`, openActor(sender.APIKey), id).Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	for _, k := range []integration.CreatedAPIKey{sender, reader} {
		for _, url := range []string{"/sent", "/sent/" + id} {
			if w := req(k, "GET", url, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), id) {
				t.Fatal(w.Code, w.Body.String())
			}
		}
	}
	for _, url := range []string{"/sent/" + id, "/sent?mailbox=me%40allowed.test"} {
		if w := req(foreign, "GET", url, "", ""); w.Code != 404 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	t.Run("sender domain filters list, count and detail", func(t *testing.T) {
		exec(`INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,subject) SELECT 'hidden',mailbox_id,mailbox_uid,'alias@other.test','private' FROM mcms_sent_message WHERE id=$1`, id)
		w := req(reader, "GET", "/sent", "", "")
		var list ops.SentListResult
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil || list.Total != 1 || len(list.Items) != 1 || list.Items[0].ID != id {
			t.Fatal(w.Code, w.Body.String())
		}
		if w = req(reader, "GET", "/sent/hidden", "", ""); w.Code != 404 {
			t.Fatal(w.Code, w.Body.String())
		}
	})
	t.Run("durable hash and pending receipt survive expired reservation", func(t *testing.T) {
		api.openRates = openRateLimiter{}
		exec(`DELETE FROM mcms_idempotency WHERE idem_key='delivery'`)
		if w := req(sender, "POST", path, strings.Replace(body, "hello", "changed", 1), "delivery"); w.Code != 409 {
			t.Fatal(w.Code, w.Body.String())
		}
		exec(`UPDATE mcms_sent_message SET status='pending' WHERE id=$1`, id)
		if w := req(sender, "POST", path, body, "delivery"); w.Code != 409 || w.Header().Get("Retry-After") != "2" {
			t.Fatal(w.Code, w.Body.String())
		}
		var active bool
		if err := pool.QueryRow(ctx, `SELECT state='in_progress' AND response_body='{}'::jsonb AND lease_until>now()+interval '90 seconds' FROM mcms_idempotency WHERE idem_key='delivery'`).Scan(&active); err != nil || !active {
			t.Fatal(active, err)
		}
		exec(`UPDATE mcms_sent_message SET pending_until=clock_timestamp()-interval '1 second' WHERE id=$1`, id)
		exec(`UPDATE mcms_idempotency SET lease_until=now()`)
		if w := req(sender, "POST", path, body, "delivery"); w.Code != 502 || w.Header().Get("Retry-After") != "" || !strings.Contains(w.Body.String(), `"status":"unknown"`) {
			t.Fatal(w.Code, w.Body.String())
		}
	})
	t.Run("failed receipt replays live delivery detail", func(t *testing.T) {
		api.openRates = openRateLimiter{}
		exec(`DELETE FROM mcms_idempotency WHERE idem_key='delivery'`)
		exec(`UPDATE mcms_sent_message SET status='failed',error_message='recipient rejected' WHERE id=$1`, id)
		for attempt := 0; attempt < 2; attempt++ {
			w := req(sender, "POST", path, body, "delivery")
			if w.Code != 502 || !strings.Contains(w.Body.String(), "recipient rejected") || (w.Header().Get("X-Idempotency-Replayed") == "true") != (attempt == 1) {
				t.Fatal(w.Code, w.Header(), w.Body.String())
			}
		}
	})
	t.Run("deleted replay cannot restore message content", func(t *testing.T) {
		var minimal bool
		if err := pool.QueryRow(ctx, `SELECT response_body=jsonb_build_object('sentId',$1::text,'status','failed') FROM mcms_idempotency WHERE idem_key='delivery'`, id).Scan(&minimal); err != nil || !minimal {
			t.Fatal(minimal, err)
		}
		var uid string
		if err := pool.QueryRow(ctx, `SELECT mailbox_uid FROM mcms_managed_mailbox`).Scan(&uid); err != nil {
			t.Fatal(err)
		}
		if err := api.Ops.DeleteSentMessage(ctx, map[string]string{"me@allowed.test": uid}, id); err != nil {
			t.Fatal(err)
		}
		w := req(sender, "POST", path, body, "delivery")
		if w.Code != 409 || w.Header().Get("X-Idempotency-Replayed") != "true" || !strings.Contains(w.Body.String(), id) || strings.Contains(w.Body.String(), "hello") {
			t.Fatal(w.Code, w.Body.String())
		}
		exec(`DELETE FROM mcms_idempotency`)
		if w = req(sender, "POST", path, strings.Replace(body, "hello", "changed", 1), "delivery"); w.Code != 409 || !strings.Contains(w.Body.String(), ops.ErrIdempotencyMismatch.Error()) {
			t.Fatal(w.Code, w.Body.String())
		}
		// Legacy receipt with empty request_hash must also conflict on Open API replay.
		exec(`UPDATE mcms_sent_message SET request_hash='' WHERE id=$1`, id)
		exec(`DELETE FROM mcms_idempotency`)
		if w = req(sender, "POST", path, body, "delivery"); w.Code != 409 || !strings.Contains(w.Body.String(), ops.ErrIdempotencyMismatch.Error()) {
			t.Fatal("expected 409 for legacy empty request_hash", w.Code, w.Body.String())
		}
	})
	t.Run("accepted without idempotency key and receipt update failed", func(t *testing.T) {
		api.openRates = openRateLimiter{}
		exec(`CREATE FUNCTION reject_finalize() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'receipt offline'; END $$;
 CREATE TRIGGER reject_finalize BEFORE UPDATE OF status ON mcms_sent_message FOR EACH ROW WHEN (NEW.status='sent') EXECUTE FUNCTION reject_finalize()`)
		defer exec(`DROP TRIGGER reject_finalize ON mcms_sent_message`)
		go func() { done <- req(sender, "POST", path, body, "") }()
		ln.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
		c, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		acceptAliasMail(t, c, "alias@allowed.test")
		w := <-done
		var res struct {
			Message ops.SentMessage
			Error   string
		}
		if w.Code != 500 || w.Header().Get("Retry-After") != "" || json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Message.ID == "" || res.Message.Status != "pending" || res.Error == "" {
			t.Fatal(w.Code, w.Header(), w.Body)
		}
	})
	id = "previous-owner"
	exec(`INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address) SELECT $1,address,mailbox_uid,address FROM mcms_managed_mailbox`, id)
	if w := req(sender, "GET", "/sent/"+id, "", ""); w.Code != 200 {
		t.Fatal(w.Code)
	}
	exec(`UPDATE mcms_managed_mailbox SET mailbox_uid='replacement'`)
	if w := req(sender, "GET", "/sent/"+id, "", ""); w.Code != 404 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := req(reader, "GET", "/sent", "", ""); w.Code != 200 || strings.Contains(w.Body.String(), id) {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestOpenAuthFailuresByIP(t *testing.T) {
	pool := openAPITestDB(t)
	api := API{Integrations: integration.New(pool)}
	router := chi.NewRouter()
	api.registerOpenAPI(router)
	request := func(ip string, want int) {
		t.Helper()
		r := httptest.NewRequest("GET", "/open/v1/health", nil)
		r.RemoteAddr = ip + ":1234"
		r.Header.Set("Authorization", "Bearer mcms_live_"+rand.Text())
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want || want == 429 && w.Header().Get("Retry-After") == "" || want == 503 && !strings.Contains(w.Body.String(), "开放平台认证服务暂不可用") {
			t.Fatalf("%s: want %d, got %d %s", ip, want, w.Code, w.Body.String())
		}
	}
	const source = "192.0.2.1"
	// Missing authentication table: infrastructure errors never exhaust the IP.
	for range 21 {
		request(source, 503)
	}
	if err := api.Integrations.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		request(source, 401)
	}
	request(source, 429)
	request("192.0.2.2", 401)
	pool.Close()
	request(source, 429) // Admission precedes even a broken credential lookup.
	request("192.0.2.2", 503)
	if window, retry := api.openRates.beginAuth(source, time.Now().Add(2*time.Minute)); retry != 0 || window.count != 1 || len(api.openRates.authWindows) != 1 {
		t.Fatal("expired windows retained")
	}
}

func TestOpenRateLimit(t *testing.T) {
	api := API{OpenReadRPM: 2, OpenWriteRPM: 1}
	for _, tc := range []struct {
		method, key      string
		ok               bool
		remaining, limit string
	}{{"GET", "a", true, "1", "2"}, {"POST", "a", true, "0", "1"}, {"DELETE", "a", false, "0", "1"}, {"GET", "a", true, "0", "2"}, {"GET", "a", false, "0", "2"}, {"GET", "b", true, "1", "2"}} {
		w := httptest.NewRecorder()
		ok := api.allowOpenRequest(w, tc.method, tc.key)
		if ok != tc.ok || w.Header().Get("X-RateLimit-Limit") != tc.limit || w.Header().Get("X-RateLimit-Remaining") != tc.remaining || (!ok && (w.Code != 429 || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), "API 调用频率超出限制"))) {
			t.Fatal(tc, w.Code, w.Header())
		}
	}
	now := time.Now().Add(3 * time.Minute)
	api.openRates.take("new", 2, 2, now)
	if len(api.openRates.buckets) != 1 {
		t.Fatal("stale buckets retained")
	}
}

type brokenExportWriter struct{ *httptest.ResponseRecorder }

func (w brokenExportWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func TestOpenExportFailures(t *testing.T) {
	pool := openAPITestDB(t)
	api := API{Store: inbox.New(pool), Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: "me@test.example"}}}}
	for _, tc := range []struct {
		query string
		code  int
	}{{"folder=oops", 400}, {"limit=5001", 400}, {"q=" + strings.Repeat("x", 257), 400}, {"folder=all", 503}} {
		w := httptest.NewRecorder()
		api.openExportMessages(w, httptest.NewRequest("GET", "/export?"+tc.query, nil))
		if w.Code != tc.code || strings.Contains(w.Header().Get("Content-Type"), "ndjson") {
			t.Fatal(w.Code, w.Header())
		}
	}
	if err := domain.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	_, err := pool.Exec(t.Context(), `CREATE VIEW mcms_inbox_message AS SELECT 'me@test.example'::text AS mailbox_id,'msg'::text AS email_id,1::bigint AS sync_seq,''::text AS message_id,''::text AS subject,''::text AS sender,''::text AS recipients,now() AS received_at,''::text AS snippet,false AS unread,false AS starred,false AS has_attachments,'{}'::text[] AS folder_roles`)
	if err != nil {
		t.Fatal(err)
	}
	w := brokenExportWriter{httptest.NewRecorder()}
	defer func() {
		if got := recover(); got != http.ErrAbortHandler || w.Code != 200 {
			t.Fatalf("abort=%v code=%d", got, w.Code)
		}
	}()
	api.openExportMessages(w, httptest.NewRequest("GET", "/export", nil))
}

func TestOpenTransientAuthFailureRefundsOneToken(t *testing.T) {
	ctx := t.Context()
	pool := openAPITestDB(t)
	api := API{Integrations: integration.New(pool), OpenReadRPM: 2, OpenWriteRPM: 1}
	if err := api.Integrations.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, err := api.Integrations.CreateKey(ctx, integration.CreateKeyInput{Name: "refund", Scopes: []string{"messages:read"}})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.registerOpenAPI(router)
	request := func(want int) {
		t.Helper()
		r := httptest.NewRequest("GET", "/open/v1/health", nil)
		r.Header.Set("Authorization", "Bearer "+key.Token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("want %d: got %d %s", want, w.Code, w.Body)
		}
	}
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(key.Token)))
	if !api.allowOpenRequest(httptest.NewRecorder(), "POST", id) {
		t.Fatal("write denied")
	}
	request(200)
	if _, err := pool.Exec(ctx, `ALTER TABLE mcms_api_key RENAME TO offline`); err != nil {
		t.Fatal(err)
	}
	request(503)
	if _, err := pool.Exec(ctx, `ALTER TABLE offline RENAME TO mcms_api_key`); err != nil {
		t.Fatal(err)
	}
	request(200)
	request(429)
	if api.allowOpenRequest(httptest.NewRecorder(), "POST", id) {
		t.Fatal("503 reset write quota")
	}
}

func TestOpenRateDenialSkipsAuthenticationQuery(t *testing.T) {
	pool := openAPITestDB(t)
	api := API{Integrations: integration.New(pool), OpenReadRPM: 1}
	ctx := t.Context()
	if err := api.Integrations.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, err := api.Integrations.CreateKey(ctx, integration.CreateKeyInput{Name: "admission", Scopes: []string{"messages:read"}})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.registerOpenAPI(router)
	request := func() int {
		r := httptest.NewRequest("GET", "/open/v1/health", nil)
		r.Header.Set("Authorization", "Bearer "+key.Token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w.Code
	}
	if code := request(); code != 200 {
		t.Fatal(code)
	}
	pool.Close()
	if code := request(); code != 429 {
		t.Fatal(code)
	}
}

func TestOpenSearchAndDiscovery(t *testing.T) {
	ctx := t.Context()
	pool := openAPITestDB(t)
	dir, err := domain.NewDirectory(ctx, pool, nil, "mx.a.test", "", "svc@a.test", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	api := API{Directory: dir, Store: inbox.New(pool), Integrations: integration.New(pool), PublicIMAPHost: "imap.a.test", PublicIMAPPort: 993}
	if err := api.Store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := api.Integrations.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES('a','a.test',true,'[]'),('b','b.test',true,'[]');
 INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES ('me@a.test','a','1'),('svc@a.test','a','2'),('unresolved@a.test','a',''),('me@b.test','b','3');
 UPDATE mcms_managed_mailbox SET aliases='[{"address":"hidden@b.test"},{"address":"work@a.test"},{"address":"svc@a.test"}]' WHERE address='me@a.test';
 INSERT INTO mcms_inbox_sync(mailbox_id) SELECT address FROM mcms_managed_mailbox;
 INSERT INTO mcms_inbox_message(mailbox_id,email_id,message_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch)
 SELECT mailbox_id,'local','<abc@host>','report','Alice','','2024-01-05T12:00Z','',true,false,false,'{inbox}',E'report\nAlice\nBoarding MU5101','','1' FROM mcms_inbox_sync;
 UPDATE mcms_inbox_message SET body_chars=char_length('Boarding MU5101');`)
	if err != nil {
		t.Fatal(err)
	}
	create := func(domains []string) string {
		k, err := api.Integrations.CreateKey(ctx, integration.CreateKeyInput{Name: "read", AllowedDomains: domains, Scopes: []string{"messages:read", "mailboxes:read"}})
		if err != nil {
			t.Fatal(err)
		}
		return k.Token
	}
	scoped, all := create([]string{"a.test"}), create(nil)
	router := chi.NewRouter()
	api.Register(router)
	get := func(path, token, cookie string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "mcms_session", Value: cookie})
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return w
	}
	search := func(query, token string, boxes ...string) {
		t.Helper()
		w := get("/open/v1/messages?"+query, token, "", 200)
		var result inbox.Result
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Items == nil || len(result.Items) != len(boxes) || result.HasMore {
			t.Fatal(w.Body, err)
		}
		for i, box := range boxes {
			if result.Items[i].Address != box || result.Items[i].MessageID != "<abc@host>" {
				t.Fatal(result)
			}
		}
	}
	// Keep both persisted owners and messages after a configuration removal.
	api.Auth = auth.New(pool)
	api.Config.Mailboxes = []receiveconfig.Mailbox{{Address: "svc@a.test"}, {Address: "removed@a.test"}}
	_, err = pool.Exec(ctx, `INSERT INTO mcms_static_mailbox(address,account_id,mailbox_uid) VALUES ('removed@a.test','old','old-uid'),('replaced@a.test','new','new-uid');
 INSERT INTO mcms_inbox_sync(mailbox_id) SELECT address FROM mcms_static_mailbox;
 INSERT INTO mcms_inbox_message(mailbox_id,email_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch)
 SELECT address,'secret','','','',now(),'',false,false,false,'{}','','',1 FROM mcms_static_mailbox`)
	if err != nil {
		t.Fatal(err)
	}
	api.Clients = map[string]clientEntry{"replaced@a.test": {static: true, uid: "prior-uid"}}
	search("", all, "me@a.test", "me@b.test")
	for _, path := range []string{"mailboxes?address=replaced@a.test", "messages?mailbox=replaced@a.test", "sync/messages?mailbox=replaced@a.test", "export/messages?mailbox=replaced@a.test", "messages/me@a.test/local/raw"} {
		get("/open/v1/"+path, all, "", 409)
	}
	delete(api.Clients, "replaced@a.test")
	for _, path := range []string{"mailboxes", "sync/messages", "export/messages"} {
		body := get("/open/v1/"+path, all, "", 200).Body.String()
		if !strings.Contains(body, "me@a.test") || strings.Contains(body, "svc@a.test") || strings.Contains(body, "removed@a.test") || strings.Contains(body, "unresolved@a.test") {
			t.Fatal(path, body)
		}
	}
	api.Auth = nil
	api.Config.Mailboxes = nil
	search("domain=b.test", all, "me@b.test")
	search("", scoped, "me@a.test")
	search("domain=b.test", scoped)
	search("sender=ali&after=2024-01-05&before=2024-01-05&messageId=abc%40host&q=report", scoped, "me@a.test")
	const bodyURL = "/open/v1/messages?mailbox=me%40a.test&folder=inbox&searchIn=body&q="
	for term, matches := range map[string]int{"mu51+BOARD": 1, "Alice": 0, "report": 0, "report+MU": 0} {
		w := get(bodyURL+term, scoped, "", 200)
		var result inbox.Result
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.SearchIn != "body" || len(result.Items) != matches {
			t.Fatalf("body search %q: %s, %v", term, w.Body, err)
		}
	}
	search("searchIn=body&q=boarding", scoped, "me@a.test")
	for _, query := range []string{"searchIn=body", "searchIn=body&q=+", "searchIn=bad&q=x", "searchIn=body&searchIn=all&q=a", "searchIn=body&q=a&q=b"} {
		get("/open/v1/messages?"+query, scoped, "", 400)
	}
	for _, query := range []string{"sender=Bob", "after=2025-01-01", "before=2023-01-01", "messageId=other", "q=unknown"} {
		search(query, scoped)
	}
	api.AddStaticClient("me@a.test", nil)
	api.AddStaticClient("empty@a.test", nil)
	api.AddStaticClient("me@b.test", nil)
	w := get("/open/v1/mailboxes?q=work&domain=a.test&address=me%40a.test&unreadOnly=true&sort=unread&limit=1&offset=0", scoped, "", 200)
	var page struct {
		Mailboxes       []mailboxSummary
		Total, TotalAll int
		HasMore         bool
		Domains         []domainSummary
		Summary         map[string]int
		Connection      map[string]any
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Mailboxes) != 1 || page.Mailboxes[0].UnreadCount != 1 || len(page.Mailboxes[0].Aliases) != 1 || page.Summary["aliasCount"] != 1 || page.Summary["unread"] != 1 || len(page.Domains) != 1 || page.Domains[0].Name != "a.test" || page.Connection["imap"] == nil || page.Total != 1 || page.TotalAll != 1 || page.HasMore || strings.Contains(w.Body.String(), "hidden") {
		t.Fatal(w.Body, err)
	}
	for _, query := range []string{"q=hidden", "offset=2", "domain=b.test", "address="} {
		if w := get("/open/v1/mailboxes?"+query, scoped, "", 200); !strings.Contains(w.Body.String(), `"mailboxes":[]`) {
			t.Fatal(w.Body)
		}
	}
	for _, query := range []string{"sort=oops", "limit=201", "offset=-1"} {
		get("/open/v1/mailboxes?"+query, scoped, "", 400)
	}
	if w := get("/open/v1/health", scoped, "", 200); !strings.Contains(w.Body.String(), `"imap":{"host":"imap.a.test","port":993,"security":"TLS"}`) {
		t.Fatal(w.Body)
	}
	spec := func(path, token, cookie string) {
		t.Helper()
		w := get(path+"?download=1", token, cookie, 200)
		if w.Header().Get("Content-Type") != "application/yaml; charset=utf-8" || w.Header().Get("Content-Disposition") != `attachment; filename="mcms-open-v1.openapi.yaml"` || !bytes.Equal(w.Body.Bytes(), docs.OpenAPIOpenV1) {
			t.Fatal(path, w.Header())
		}
	}
	t.Run("atomic directory snapshot", func(t *testing.T) {
		// Block the message read while committing the new mailbox and its first
		// message before a higher-sequence message in a previously known mailbox.
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `LOCK TABLE mcms_inbox_message IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		path := "/open/v1/sync/messages?domain=a.test"
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set("Authorization", "Bearer "+scoped)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			done <- w
		}()
		for start := time.Now(); ; {
			var waiting bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_locks WHERE relation='mcms_inbox_message'::regclass AND NOT granted)`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				break
			}
			if time.Since(start) > 5*time.Second {
				t.Fatal("sync never reached message table")
			}
			time.Sleep(10 * time.Millisecond)
		}
		_, err = tx.Exec(ctx, `INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES('new@a.test','a','4');
 INSERT INTO mcms_inbox_sync(mailbox_id) VALUES ('new@a.test');
 INSERT INTO mcms_inbox_message(mailbox_id,email_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch)
 VALUES('new@a.test','first','','','',now(),'',false,false,false,'{}','','',1),('me@a.test','later','','','',now(),'',false,false,false,'{}','','',1)`)
		if err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		w := <-done
		var page inbox.SyncPage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatal(w.Code, w.Body)
		}
		next := get(fmt.Sprintf("%s&cursor=%d", path, page.NextCursor), scoped, "", 200)
		if !strings.Contains(w.Body.String()+next.Body.String(), "new@a.test") {
			t.Fatal("skipped new mailbox", w.Body, next.Body)
		}
	})
	t.Run("configured static outage", func(t *testing.T) {
		const addr = "down@a.test"
		api.staticAddresses = []string{addr}
		defer func() { api.staticAddresses = nil; delete(api.Clients, addr) }()
		if _, err := pool.Exec(ctx, `INSERT INTO mcms_static_mailbox(address,account_id,mailbox_uid) VALUES ('down@a.test','s','verified');
 INSERT INTO mcms_inbox_sync(mailbox_id) VALUES ('down@a.test');
 INSERT INTO mcms_inbox_message(mailbox_id,email_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch)
 VALUES('down@a.test','missed','','','',now(),'',false,false,false,'{}','','',1),('me@a.test','newer','','','',now(),'',false,false,false,'{}','','',1)`); err != nil {
			t.Fatal(err)
		}
		const path = "/open/v1/sync/messages"
		get(path, all, "", 503)
		api.Directory = nil
		api.Auth = auth.New(pool)
		get(path, all, "", 503)
		api.Clients[addr] = clientEntry{static: true, uid: "verified"}
		if body := get(path, all, "", 200).Body.String(); !strings.Contains(body, addr) || strings.Contains(body, "me@a.test") {
			t.Fatal(body)
		}
		delete(api.Clients, addr)
		api.Directory = dir
		api.Auth = nil
		get(path+"?domain=b.test", all, "", 200)
		api.Clients[addr] = clientEntry{static: true, uid: "verified"}
		if !strings.Contains(get(path, all, "", 200).Body.String(), addr) {
			t.Fatal("missing recovered mailbox")
		}
		delete(api.Clients, addr)
		api.staticAddresses = []string{}
		if strings.Contains(get(path, all, "", 200).Body.String(), addr) {
			t.Fatal("removed mailbox returned")
		}
	})
	const open = "/open/v1/openapi.yaml"
	const admin = "/api/v1/admin/openapi.yaml"
	get(open, "", "", 401)
	api.Directory = nil // The embedded spec is independent of directory availability.
	get(admin, scoped, "", 401)
	spec(open, scoped, "")
	for _, role := range []string{auth.SuperAdmin, auth.DomainAdmin, auth.Member} {
		api.sessions[sha256.Sum256([]byte(role))] = session{identity: auth.SessionRecord{Role: role, AuthSource: auth.DBUser}, expires: time.Now().Add(time.Hour)}
		if role == auth.Member {
			get(admin, "", role, 403)
		} else {
			spec(admin, "", role)
		}
	}
}

func TestOpenSpecRouteCoverage(t *testing.T) {
	router := chi.NewRouter()
	new(API).registerOpenAPI(router)
	spec := strings.ReplaceAll(string(docs.OpenAPIOpenV1), "\r\n", "\n")
	err := chi.Walk(router, func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		p := strings.TrimPrefix(path, "/open/v1")
		_, section, ok := strings.Cut(spec, "\n  "+p+":\n")
		section, _, _ = strings.Cut(section, "\n  /")
		if !ok || !strings.Contains("\n"+section, "\n    "+strings.ToLower(method)+":\n") {
			t.Errorf("undocumented %s %s", method, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestOpenMessageEnvelope(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			fmt.Fprint(w, `{"apiUrl":"/api","downloadUrl":"/{accountId}/{blobId}","primaryAccounts":{"urn:ietf:params:jmap:mail":"acct"}}`)
			return
		}
		var call struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			t.Error(err)
			return
		}
		switch string(call.MethodCalls[0][0]) {
		case `"Mailbox/get"`:
			fmt.Fprint(w, `{"methodResponses":[["Mailbox/get",{"accountId":"acct","list":[{"id":"I","role":"inbox"}]},"mcms"]]}`)
		case `"Email/get"`:
			fmt.Fprint(w, `{"methodResponses":[["Email/get",{"accountId":"acct","list":[{"id":"id","messageId":["id@a"],"replyTo":[{"email":"reply@a"}],"to":[{"email":"to@a"}],"cc":[{"email":"cc@a"}],"mailboxIds":{"I":true},"inReplyTo":["parent@a"],"references":["ref@a"],"header:Delivered-To:asText":"alias@a"}]},"mcms"]]}`)
		default:
			t.Error("unexpected call", call)
		}
	}))
	defer srv.Close()
	api := API{}
	old := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	defer func() { http.DefaultTransport = old }()
	client, err := stalwart.New(srv.URL, "me@a.test", "password")
	if err != nil {
		t.Fatal(err)
	}
	api.Clients = map[string]clientEntry{"me@a.test": {client: client, static: true, uid: "uid-me"}}
	router := chi.NewRouter()
	router.Get("/open/v1/messages/{mailbox}/{id}", api.openMessageDetail)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/open/v1/messages/me@a.test/id", nil))
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || got["messageId"] != "<id@a>" {
		t.Fatal(w.Body, err)
	}
	for field, value := range map[string]string{"replyTo": "reply@a", "cc": "cc@a", "toAddresses": "to@a", "inReplyTo": "<parent@a>", "references": "<ref@a>", "folderRoles": "inbox", "deliveredTo": "alias@a"} {
		if !reflect.DeepEqual(got[field], []any{value}) {
			t.Error(field, got[field])
		}
	}
}

func TestIndexedDetailSequence(t *testing.T) {
	ctx := t.Context()
	pool := openAPITestDB(t)
	api := API{Store: inbox.New(pool)}
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := api.Store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_static_mailbox(address,account_id,mailbox_uid) VALUES ('me@test','s','uid');INSERT INTO mcms_inbox_sync(mailbox_id) VALUES('me@test')`); err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err := pool.QueryRow(ctx, `INSERT INTO mcms_inbox_message(mailbox_id,email_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch)
 VALUES ('me@test','msg','','','',now(),'',false,false,false,'{}','','',1) RETURNING sync_seq`).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	api.writeMessageDetail(w, httptest.NewRequest("GET", "/", nil), nil, "me@test", "uid", stalwart.Message{ID: "msg"})
	var got inbox.Item
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.SyncSeq != seq || seq == 0 {
		t.Fatal(seq, w.Body)
	}
}

func TestOpenStaticOnlyMailboxUID(t *testing.T) {
	ctx := t.Context()
	pool := openAPITestDB(t)
	api := API{Auth: auth.New(pool), Store: inbox.New(pool), Integrations: integration.New(pool), JMAPURL: "https://jmap.example.test"}
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, migrate := range []func(context.Context) error{api.Auth.Migrate, api.Store.Migrate, api.Integrations.Migrate} {
		if err := migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	const addr = "box@static.test"
	var uid string
	if err := pool.QueryRow(ctx, `INSERT INTO mcms_static_mailbox(address,account_id) VALUES ($1,'acct') RETURNING mailbox_uid`, addr).Scan(&uid); err != nil || uid == "" {
		t.Fatal(uid, err)
	}
	api.Clients = map[string]clientEntry{addr: {static: true, uid: uid, accountID: "acct"}}
	api.Config.Mailboxes = []receiveconfig.Mailbox{{Address: addr}}
	key, err := api.Integrations.CreateKey(ctx, integration.CreateKeyInput{Name: "static", Scopes: []string{"mailboxes:read", "messages:send"}})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.Register(router)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/open/v1/"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key.Token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	w := request("GET", "mailboxes", "")
	var page struct{ Mailboxes []mailboxSummary }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Mailboxes) != 1 || page.Mailboxes[0].MailboxUID != uid {
		t.Fatal(w.Code, w.Body)
	}
	for _, field := range []string{`"draftId":"console"`, `"draftRevision":1`} {
		w := request("POST", "messages/send", `{"fromMailbox":"box@static.test",`+field+`}`)
		if w.Code != 400 {
			t.Fatal(w.Code, w.Body)
		}
	}
}
