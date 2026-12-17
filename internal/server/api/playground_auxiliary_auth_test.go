package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// The playground's tokenize routes sit behind the same sign-in and the same
// playground.use check as its chat route: a caller refused one is refused the
// other with the same answer, and the gateway handler never sees the request.
// A credential the playground accepts reaches it with the caller's claims.
func TestPlaygroundTokenizeIsGuardedAsThePlaygroundChat(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "playground-auxiliary-auth.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, _, _, err := st.EnsureAdmin("admin", "gpuworks-test-password-2026"); err != nil {
		t.Fatal(err)
	}
	signer, err := auth.NewTokenSigner("playground-auxiliary-secret", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var reached []string
	gateway := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := auth.ClaimsFrom(r.Context()); !ok {
			t.Errorf("%s reached the gateway without claims", r.URL.Path)
		}
		reached = append(reached, r.URL.Path)
		w.WriteHeader(http.StatusOK)
	})
	router := Router(Deps{Store: st, Bus: st.Bus, AuthSigner: signer, PlaygroundV1: gateway})
	_, session := sessionLogin(t, router, "gpuworks-test-password-2026")
	admin, err := st.UserByID(1)
	if err != nil {
		t.Fatal(err)
	}
	readOnly, _, err := st.InTenant(store.DefaultTenantID).CreatePlatformToken(admin.ID, "reader", store.PlatformTokenRead, nil)
	if err != nil {
		t.Fatal(err)
	}
	writer, _, err := st.InTenant(store.DefaultTenantID).CreatePlatformToken(admin.ID, "writer", store.PlatformTokenWrite, nil)
	if err != nil {
		t.Fatal(err)
	}

	post := func(path, bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"omni","prompt":"hello"}`))
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	const chat = "/api/v1/playground/v1/chat/completions"
	for _, refused := range []struct {
		name, bearer string
		status       int
		code         string
	}{
		{"not signed in", "", http.StatusUnauthorized, ""},
		{"read-only platform token", readOnly, http.StatusForbidden, "PLATFORM_TOKEN_READ_ONLY"},
	} {
		want := post(chat, refused.bearer)
		if want.Code != refused.status || !strings.Contains(want.Body.String(), refused.code) {
			t.Fatalf("%s on chat: %d %s, want %d %s", refused.name, want.Code, want.Body, refused.status, refused.code)
		}
		for _, path := range []string{"/api/v1/playground/v1/tokenize", "/api/v1/playground/v1/detokenize"} {
			got := post(path, refused.bearer)
			if got.Code != want.Code || got.Body.String() != want.Body.String() {
				t.Fatalf("%s on %s: %d %s, want the chat answer %d %s", refused.name, path, got.Code, got.Body, want.Code, want.Body)
			}
		}
	}
	if len(reached) != 0 {
		t.Fatalf("refused callers reached the gateway: %v", reached)
	}

	for name, bearer := range map[string]string{"session": session, "write platform token": writer} {
		reached = nil
		if rec := post("/api/v1/playground/v1/tokenize", bearer); rec.Code != http.StatusOK {
			t.Fatalf("%s on tokenize: %d %s", name, rec.Code, rec.Body)
		}
		if len(reached) != 1 || reached[0] != "/api/v1/playground/v1/tokenize" {
			t.Fatalf("%s reached the gateway as %v", name, reached)
		}
	}
}
