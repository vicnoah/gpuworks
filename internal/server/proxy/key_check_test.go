package proxy

import (
	"bytes"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// failAPIKeyReads fails reads of the api_keys table while armed, the way a
// replicated read fails during a leader change (go-dqlite reports not-leader
// as driver.ErrBadConn).
func failAPIKeyReads(t *testing.T, st *store.Store) *atomic.Bool {
	t.Helper()
	var armed atomic.Bool
	const name = "auth:fail_api_key_read"
	err := st.DB().Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if armed.Load() && tx.Statement.Table == "api_keys" {
			tx.AddError(fmt.Errorf("injected leader change: %w", driver.ErrBadConn))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.DB().Callback().Query().Remove(name) })
	return &armed
}

const (
	keyCheckUnavailableBody = `{"error":{"message":"the service cannot answer right now; send the request again","type":"server_error","code":"SERVICE_UNAVAILABLE","param":null}}` + "\n"
	invalidAPIKeyBody       = `{"error":{"message":"invalid or missing API key","type":"authentication_error","code":"INVALID_API_KEY","param":null}}` + "\n"
)

// A valid key the store cannot check is not an invalid key: the client is
// told to send the request again (503, Retry-After), not to replace its key,
// and the request does not reach an engine. Once the store answers, the same
// key is served; an invalid key stays 401 throughout.
func TestGatewayAnswersAKeyItCannotCheckWith503(t *testing.T) {
	rig := newKeyScopeRig(t)
	var logs bytes.Buffer
	rig.p.log = slog.New(slog.NewTextHandler(&logs, nil))
	live, err := rig.st.InTenant(store.DefaultTenantID).CreateAPIKey("live", 0)
	if err != nil {
		t.Fatal(err)
	}
	armed := failAPIKeyReads(t, rig.st)
	armed.Store(true)
	send := func(handler http.HandlerFunc, method, path, body, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec
	}
	chat := func(key string) *httptest.ResponseRecorder {
		return send(rig.p.Handler(), http.MethodPost, "/v1/chat/completions", `{"model":"alpha","messages":[]}`, key)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"chat":   chat(live),
		"models": send(rig.p.ModelsHandler(), http.MethodGet, "/v1/models", "", live),
	} {
		if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != keyCheckUnavailableBody {
			t.Fatalf("%s with a key the store cannot check = %d %s, want 503 %s", name, rec.Code, rec.Body, keyCheckUnavailableBody)
		}
		if got := rec.Header().Get("Retry-After"); got != "2" {
			t.Fatalf("%s Retry-After = %q, want 2", name, got)
		}
		if rec.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s names no request", name)
		}
	}
	if hits := rig.upstreamHits.Load(); hits != 0 {
		t.Fatalf("a request whose key was not checked reached an engine (%d hits)", hits)
	}
	// The cause is logged once for the burst, not per request.
	if n := strings.Count(logs.String(), "proxy could not check the API key"); n != 1 || !strings.Contains(logs.String(), "injected leader change") {
		t.Fatalf("log has %d key-check lines, want 1 naming the store error:\n%s", n, logs.String())
	}

	armed.Store(false)
	if rec := chat(live); rec.Code != http.StatusOK {
		t.Fatalf("valid key after the store recovered = %d %s", rec.Code, rec.Body)
	}
	for _, key := range []string{"gpw_bogus_secret", live + "x"} {
		rec := chat(key)
		if rec.Code != http.StatusUnauthorized || rec.Body.String() != invalidAPIKeyBody || rec.Header().Get("Retry-After") != "" {
			t.Fatalf("invalid key %q = %d %q Retry-After=%q, want 401 %s", key, rec.Code, rec.Body, rec.Header().Get("Retry-After"), invalidAPIKeyBody)
		}
	}
}

// The batch entry tells the same two cases apart: Identify's error is
// store.ErrInvalidAPIKey only for a refused key.
func TestIdentifyTellsAnUncheckedKeyFromAnInvalidOne(t *testing.T) {
	rig := newKeyScopeRig(t)
	live, err := rig.st.InTenant(store.DefaultTenantID).CreateAPIKey("live", 0)
	if err != nil {
		t.Fatal(err)
	}
	armed := failAPIKeyReads(t, rig.st)
	armed.Store(true)
	req := httptest.NewRequest(http.MethodPost, "/v1/batches", nil)
	req.Header.Set("Authorization", "Bearer "+live)
	if _, err := rig.p.Identify(req); err == nil || errors.Is(err, store.ErrInvalidAPIKey) || !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("Identify with a key the store cannot check = %v, want the store's error", err)
	}
	armed.Store(false)
	if c, err := rig.p.Identify(req); err != nil || c.APIKeyID == 0 {
		t.Fatalf("Identify after the store recovered = %+v, %v", c, err)
	}
}

func TestKeyCheckLogIsRateLimited(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	var l keyCheckLog
	r := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	for range 5 {
		l.failed(log, r, errors.New("boom"))
	}
	if n := strings.Count(logs.String(), "proxy could not check the API key"); n != 1 {
		t.Fatalf("5 failures within the interval logged %d lines, want 1", n)
	}
	// Past the interval the next failure logs again and counts the rest.
	l.mu.Lock()
	l.last = l.last.Add(-keyCheckLogInterval)
	l.mu.Unlock()
	l.failed(log, r, errors.New("boom"))
	if n := strings.Count(logs.String(), "proxy could not check the API key"); n != 2 || !strings.Contains(logs.String(), "suppressed_since_last=4") {
		t.Fatalf("log after the interval:\n%s", logs.String())
	}
}

const userDisabledBody = `{"error":{"message":"this account is disabled; ask an administrator to enable it","type":"permission_error","code":"USER_DISABLED","param":null}}` + "\n"

// The key of a disabled account is refused with the code that says so
// (ADR 0085 decision 7), 403 and not a 401 telling the client to replace a
// key that is fine. Only the whole secret learns it: a wrong secret on the
// same prefix stays INVALID_API_KEY. Nothing reaches an engine, nothing is
// logged as a store failure, and enabling the account serves the key again.
func TestGatewayRefusesADisabledAccountsKeyWithUserDisabled(t *testing.T) {
	rig := newKeyScopeRig(t)
	var logs bytes.Buffer
	rig.p.log = slog.New(slog.NewTextHandler(&logs, nil))
	owner := store.User{TenantID: store.DefaultTenantID, Username: "dora", PasswordHash: "x", Role: "user"}
	if err := rig.st.DB().Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	key, err := rig.st.InTenant(store.DefaultTenantID).CreateAPIKey("dora", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.st.DisableUser(owner.ID); err != nil {
		t.Fatal(err)
	}
	send := func(handler http.HandlerFunc, method, path, body, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec
	}
	chat := func(key string) *httptest.ResponseRecorder {
		return send(rig.p.Handler(), http.MethodPost, "/v1/chat/completions", `{"model":"alpha","messages":[]}`, key)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"chat":   chat(key),
		"models": send(rig.p.ModelsHandler(), http.MethodGet, "/v1/models", "", key),
	} {
		if rec.Code != http.StatusForbidden || rec.Body.String() != userDisabledBody || rec.Header().Get("Retry-After") != "" {
			t.Fatalf("%s with a disabled account's key = %d %s, want 403 %s", name, rec.Code, rec.Body, userDisabledBody)
		}
	}
	if rec := chat(key + "x"); rec.Code != http.StatusUnauthorized || rec.Body.String() != invalidAPIKeyBody {
		t.Fatalf("wrong secret on a disabled account's key = %d %s, want 401 %s", rec.Code, rec.Body, invalidAPIKeyBody)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/batches", nil)
	req.Header.Set("Authorization", "Bearer "+key)
	if _, err := rig.p.Identify(req); !errors.Is(err, store.ErrUserDisabled) {
		t.Fatalf("Identify with a disabled account's key = %v, want store.ErrUserDisabled", err)
	}
	if hits := rig.upstreamHits.Load(); hits != 0 {
		t.Fatalf("a disabled account's request reached an engine (%d hits)", hits)
	}
	if strings.Contains(logs.String(), "proxy could not check the API key") {
		t.Fatalf("a refused key was logged as a store failure:\n%s", logs.String())
	}
	if _, err := rig.st.EnableUser(owner.ID); err != nil {
		t.Fatal(err)
	}
	if rec := chat(key); rec.Code != http.StatusOK {
		t.Fatalf("key after the account was enabled = %d %s", rec.Code, rec.Body)
	}
}
