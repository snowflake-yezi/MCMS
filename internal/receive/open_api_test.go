package receive

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/domain"
	"mcms/internal/domaincore"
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

func TestOpenAPIAliasDomainScopeAndIdempotencyRedaction(t *testing.T) {
	pool := openAPITestDB(t)
	ctx := t.Context()

	integrations := integration.New(pool)
	if err := integrations.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	var failSetAliases atomic.Bool
	var createdAccounts atomic.Int32
	var deletedAccounts atomic.Int32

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

		var result string
		switch method {
		case "x:Account/set":
			if createMap, ok := args["create"].(map[string]any); ok && len(createMap) > 0 {
				n := createdAccounts.Add(1)
				createdObj := map[string]any{}
				for k := range createMap {
					createdObj[k] = map[string]any{"id": fmt.Sprintf("acct_%d", n)}
				}
				raw, _ := json.Marshal(map[string]any{"created": createdObj})
				result = string(raw)
			} else if destroyList, ok := args["destroy"].([]any); ok && len(destroyList) > 0 {
				deletedAccounts.Add(int32(len(destroyList)))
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
	defer mockStalwart.Close()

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

	scopedKey, err := integrations.CreateKey(ctx, integration.CreateKeyInput{
		Name:           "Scoped Key",
		Scopes:         []string{"mailboxes:write", "mailboxes:read"},
		AllowedDomains: []string{"allowed.test"},
	})
	if err != nil {
		t.Fatal(err)
	}

	api := &API{Directory: dir, Integrations: integrations}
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
	replay := doReq("POST", "/open/v1/mailboxes", map[string]any{
		"domain":               "allowed.test",
		"localPart":            "bob",
		"autoGeneratePassword": true,
	}, "idem-bob-1")
	if replay.Code != 201 || replay.Header().Get("X-Idempotency-Replayed") != "true" {
		t.Fatalf("expected replayed 201, got %d headers=%v", replay.Code, replay.Header())
	}
	if strings.Contains(replay.Body.String(), pass) || strings.Contains(replay.Body.String(), `"password"`) {
		t.Fatalf("replayed response leaked password: %s", replay.Body.String())
	}
}
