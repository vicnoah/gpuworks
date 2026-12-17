package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// lockAccountRow writes a lock straight to the table, as a lock written by
// another process: this server's caches are not told.
func lockAccountRow(t *testing.T, rig *tokenRig, id uint, until *time.Time, reason string) {
	t.Helper()
	if err := rig.st.DB().Exec("UPDATE users SET locked_at = ?, locked_until = ?, lock_reason = ? WHERE id = ?",
		time.Now().UTC().Add(-time.Minute), until, reason, id).Error; err != nil {
		t.Fatal(err)
	}
}

// A locked account (ADR 0100 decision 1): its password sign-in is refused
// with ACCOUNT_LOCKED naming the reason and the end, only after the password
// matched; its session reads as gone (401); its platform token is refused
// with ACCOUNT_LOCKED. Literal wire JSON.
func TestALockedAccountIsRefusedWithItsLock(t *testing.T) {
	rig := newTokenRig(t)
	t.Cleanup(func() { _ = rig.st.Close() })
	user, session := disabledAccountUser(t, rig, "member")
	token, _, err := rig.st.InTenant(store.DefaultTenantID).CreatePlatformToken(user.ID, "member-ci", store.PlatformTokenRead, nil)
	if err != nil {
		t.Fatal(err)
	}
	until := time.Date(2099, 1, 2, 3, 4, 5, 0, time.UTC)
	lockAccountRow(t, rig, user.ID, &until, store.LockReasonSecurity)

	rec := rig.do("", http.MethodPost, "/api/v1/auth/login", `{"username":"member","password":"gpuworks-test-password-2026"}`)
	want := `{"code":"ACCOUNT_LOCKED","error":"this account is locked; ask an administrator to unlock it","params":{"reason":"security","until":"2099-01-02T03:04:05Z"}}`
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusForbidden || got != want {
		t.Fatalf("locked login = %d\n got: %s\nwant: %s", rec.Code, got, want)
	}
	// A wrong password learns nothing about the lock.
	rec = rig.do("", http.MethodPost, "/api/v1/auth/login", `{"username":"member","password":"not-the-password-2026"}`)
	if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), ErrorAccountLocked) {
		t.Fatalf("locked login with a wrong password = %d %s, want 401 without the lock", rec.Code, rec.Body)
	}
	rec = rig.do(session, http.MethodGet, "/api/v1/auth/me", "")
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusUnauthorized ||
		got != `{"code":"AUTHENTICATION_REQUIRED","error":"authentication required"}` {
		t.Fatalf("locked session = %d %s, want 401 AUTHENTICATION_REQUIRED", rec.Code, got)
	}
	rec = rig.do(token, http.MethodGet, "/api/v1/auth/me", "")
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusForbidden || got != want {
		t.Fatalf("locked owner's platform token = %d\n got: %s\nwant: %s", rec.Code, got, want)
	}

	// A lock without an end names none.
	lockAccountRow(t, rig, user.ID, nil, store.LockReasonAdmin)
	rec = rig.do("", http.MethodPost, "/api/v1/auth/login", `{"username":"member","password":"gpuworks-test-password-2026"}`)
	want = `{"code":"ACCOUNT_LOCKED","error":"this account is locked; ask an administrator to unlock it","params":{"reason":"admin"}}`
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusForbidden || got != want {
		t.Fatalf("locked login without an end = %d\n got: %s\nwant: %s", rec.Code, got, want)
	}
}

// An account locked between the ticket's redemption and its session is
// refused on the sign-in page with ACCOUNT_LOCKED naming the lock, like a
// lock the redemption saw, not as a service failure.
func TestASignInLockedBeforeItsSessionShowsTheLock(t *testing.T) {
	var member store.User
	rig := newTokenRig(t)
	t.Cleanup(func() { _ = rig.st.Close() })
	member, _ = disabledAccountUser(t, rig, "member")
	until := time.Date(2099, 1, 2, 3, 4, 5, 0, time.UTC)
	// The redeemer answers the account as it was; the lock lands after it.
	lockAccountRow(t, rig, member.ID, &until, store.LockReasonPolicy)
	signer, err := auth.NewTokenSigner("platform-token-test-secret", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	h := Router(Deps{AuthSigner: signer, Store: rig.st, Extensions: ExtensionDeps{Features: mustGate(t, nil), Accounts: fakeRedeemer{user: &member},
		Extensions: []Extension{fakeExtension{name: "fake", routes: []RouteSpec{
			{Method: http.MethodGet, Pattern: "/x/fake/start", Access: AccessPublic, Community: true, SignIn: true}}}},
		SignIns: []SignInOption{{Source: "acme", Label: "Acme ID", Start: "/x/fake/start", Module: "fake"}}}})
	complete := httptestRequest(http.MethodGet, "/api/v1/auth/complete?ticket=t", "")
	complete.AddCookie(&http.Cookie{Name: signInBindingCookie, Value: "acme.b"})
	rec := serve(h, complete)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != signInFailurePath {
		t.Fatalf("completion = %d %q, want the sign-in page", rec.Code, rec.Header().Get("Location"))
	}
	options := httptestRequest(http.MethodGet, "/api/v1/auth/sign-in-options", "")
	for _, c := range rec.Result().Cookies() {
		if c.Name == signInRefusalCookie {
			options.AddCookie(c)
		}
	}
	got := serve(h, options).Body.String()
	want := `"refusal":{"code":"ACCOUNT_LOCKED","params":{"reason":"policy","until":"2099-01-02T03:04:05Z"},"message":"this account is locked"}`
	if !strings.Contains(got, want) {
		t.Fatalf("sign-in options = %s, want %s", got, want)
	}
}
