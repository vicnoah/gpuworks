package store_test

import (
	"database/sql/driver"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/network"
	"gpuworks.ai/gpuworks/internal/server/proxy"
	"gpuworks.ai/gpuworks/internal/server/proxy/storeplane"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

type noServingEndpoints struct{}

func (noServingEndpoints) ServingEndpoints() (map[string]network.ServingEndpoint, error) {
	return nil, nil
}

// The gateway's answer for a cached key its member has not re-read for 30 s
// is the answer for a key the store cannot check: 503 SERVICE_UNAVAILABLE
// with Retry-After, never 401, since the key may be fine. Inside the limit
// and once a re-read succeeds again the key authenticates (the request then
// names a model the gateway does not serve).
func TestGatewayAnswersAKeyUnconfirmedPastTheLimitWith503(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "gateway-apikey-unconfirmed"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var now atomic.Pointer[time.Time]
	now.Store(&start)
	st.SetAPIKeyClock(func() time.Time { return *now.Load() })
	key, err := st.InTenant(store.DefaultTenantID).CreateAPIKey("live", 0)
	if err != nil {
		t.Fatal(err)
	}
	var armed atomic.Bool
	const callback = "test:fail_api_key_reads"
	if err := st.DB().Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if armed.Load() && tx.Statement.Table == "api_keys" {
			tx.AddError(fmt.Errorf("injected leader change: %w", driver.ErrBadConn))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.DB().Callback().Query().Remove(callback) })
	px := proxy.New(storeplane.New(st), noServingEndpoints{}, nil, nil, 0)
	t.Cleanup(px.Close)
	chat := func(at time.Duration) *httptest.ResponseRecorder {
		t.Helper()
		when := start.Add(at)
		now.Store(&when)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"absent","messages":[]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		px.Handler()(rec, req)
		return rec
	}
	authenticated := func(at time.Duration, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"code":"MODEL_NOT_FOUND"`) {
			t.Fatalf("at %s = %d %s, want the key authenticated (404 MODEL_NOT_FOUND)", at, rec.Code, rec.Body)
		}
	}
	authenticated(0, chat(0))

	armed.Store(true)
	inside := 25 * time.Second
	authenticated(inside, chat(inside))
	const unavailable = `{"error":{"message":"the service cannot answer right now; send the request again","type":"server_error","code":"SERVICE_UNAVAILABLE","param":null}}` + "\n"
	for _, at := range []time.Duration{30 * time.Second, 34 * time.Second} {
		rec := chat(at)
		if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != unavailable || rec.Header().Get("Retry-After") != "2" {
			t.Fatalf("at %s with no successful re-read for 30 s = %d %q Retry-After=%q, want 503 %s", at, rec.Code, rec.Body, rec.Header().Get("Retry-After"), unavailable)
		}
	}

	armed.Store(false)
	restored := 35 * time.Second
	authenticated(restored, chat(restored))
}
