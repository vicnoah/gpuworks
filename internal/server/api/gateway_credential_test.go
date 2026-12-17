package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/benchexec"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// The check admission makes on a queued gateway run's stored credential
// (ADR 0124, 2026-12-04 amendment) answers as the gateway does: for each
// credential the playground route is asked too, through the real router,
// and the two must agree; each refusal names its reason.
func TestGatewayCredentialCheckAnswersAsTheGateway(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "gateway-credential.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, _, _, err := st.EnsureAdmin("admin", "gpuworks-test-password-2026"); err != nil {
		t.Fatal(err)
	}
	signer, err := auth.NewTokenSigner("gateway-credential-secret", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	gateway := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	router := Router(Deps{Store: st, Bus: st.Bus, AuthSigner: signer, PlaygroundV1: gateway})
	check := GatewayCredentialCheck(st, signer)

	// A session token is what a create signed in with a cookie stores: the
	// session's claims, signed.
	session := func() string {
		_, token := sessionLogin(t, router, "gpuworks-test-password-2026")
		return token
	}
	claimsOf := func(token string) auth.Claims {
		c, err := signer.Verify(token)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	dora := store.User{TenantID: store.DefaultTenantID, Username: "dora", PasswordHash: "x", Role: "user"}
	if err := st.DB().Create(&dora).Error; err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Minute)

	// reason "" is a credential the gateway accepts.
	cases := []struct {
		name   string
		bearer func() string
		reason string
	}{
		{"a live session token", session, ""},
		{"a session token past its expiry", func() string {
			short, err := auth.NewTokenSigner("gateway-credential-secret", time.Nanosecond)
			if err != nil {
				t.Fatal(err)
			}
			token, err := short.Sign(claimsOf(session()))
			if err != nil {
				t.Fatal(err)
			}
			return token
		}, benchexec.CredentialTokenExpired},
		{"a session token signed with another key", func() string {
			other, _ := auth.NewTokenSigner("some-other-secret", 24*time.Hour)
			token, _ := other.Sign(claimsOf(session()))
			return token
		}, benchexec.CredentialTokenInvalid},
		{"a session token whose session signed out", func() string {
			token := session()
			if err := st.DeleteManagementSession(claimsOf(token).SessionID); err != nil {
				t.Fatal(err)
			}
			return token
		}, benchexec.CredentialSessionEnded},
		{"a session token whose session expired", func() string {
			token := session()
			// Sessions are written in UTC and compared as written.
			res := st.DB().Model(&store.ManagementSession{}).Where("token_hash = ?", claimsOf(token).SessionID).Update("expires_at", past.UTC())
			if res.Error != nil || res.RowsAffected != 1 {
				t.Fatalf("expire the session: %v, %d rows", res.Error, res.RowsAffected)
			}
			return token
		}, benchexec.CredentialSessionEnded},
		{"a live platform token", func() string {
			full, _, err := st.InTenant(store.DefaultTenantID).CreatePlatformToken(dora.ID, "live", store.PlatformTokenWrite, nil)
			if err != nil {
				t.Fatal(err)
			}
			return full
		}, ""},
		{"a platform token past its expiry", func() string {
			full, _, err := st.InTenant(store.DefaultTenantID).CreatePlatformToken(dora.ID, "expired", store.PlatformTokenWrite, &past)
			if err != nil {
				t.Fatal(err)
			}
			return full
		}, benchexec.CredentialPlatformTokenInvalid},
		{"a deleted platform token", func() string {
			full, row, err := st.InTenant(store.DefaultTenantID).CreatePlatformToken(dora.ID, "deleted", store.PlatformTokenWrite, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.InTenant(store.DefaultTenantID).DeletePlatformToken(dora.ID, row.ID); err != nil {
				t.Fatal(err)
			}
			return full
		}, benchexec.CredentialPlatformTokenInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bearer := tc.bearer()
			assertRefusal(t, check(bearer), tc.reason)
			assertGatewayAgrees(t, router, bearer, tc.reason == "")
		})
	}

	// Locking, then disabling, the account refuses its platform token with
	// that reason; its sign-in sessions end with the lock.
	full, _, err := st.InTenant(store.DefaultTenantID).CreatePlatformToken(dora.ID, "owner-held", store.PlatformTokenWrite, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.InTenant(store.DefaultTenantID).LockUser(dora.ID, store.LockReasonAdmin, nil); err != nil {
		t.Fatal(err)
	}
	assertRefusal(t, check(full), benchexec.CredentialAccountLocked)
	assertGatewayAgrees(t, router, full, false)
	if _, err := st.DisableUser(dora.ID); err != nil {
		t.Fatal(err)
	}
	assertRefusal(t, check(full), benchexec.CredentialAccountDisabled)
	assertGatewayAgrees(t, router, full, false)
}

// assertRefusal checks the answer is nil for reason "", else a refusal
// naming reason.
func assertRefusal(t *testing.T, err error, reason string) {
	t.Helper()
	var refused *benchexec.CredentialRefused
	switch {
	case reason == "" && err != nil:
		t.Fatalf("check = %v, want accepted", err)
	case reason != "" && (!errors.As(err, &refused) || refused.Reason != reason):
		t.Fatalf("check = %v, want refused for %s", err, reason)
	}
}

// A credential that cannot be checked now, because the store cannot be
// read, is an error, never a no: the run it belongs to stays queued.
func TestGatewayCredentialCheckThatCannotBeMadeIsNotANo(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "gateway-credential-closed.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := st.EnsureAdmin("admin", "gpuworks-test-password-2026"); err != nil {
		t.Fatal(err)
	}
	signer, err := auth.NewTokenSigner("gateway-credential-secret", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	router := Router(Deps{Store: st, Bus: st.Bus, AuthSigner: signer})
	_, session := sessionLogin(t, router, "gpuworks-test-password-2026")
	admin, err := st.UserByID(1)
	if err != nil {
		t.Fatal(err)
	}
	full, _, err := st.InTenant(store.DefaultTenantID).CreatePlatformToken(admin.ID, "unread", store.PlatformTokenWrite, nil)
	if err != nil {
		t.Fatal(err)
	}
	check := GatewayCredentialCheck(st, signer)
	_ = st.Close()
	for name, bearer := range map[string]string{"session token": session, "platform token": full} {
		var refused *benchexec.CredentialRefused
		if err := check(bearer); err == nil || errors.As(err, &refused) {
			t.Fatalf("%s on a closed store: %v; want a check not made", name, err)
		}
	}
}

func assertGatewayAgrees(t *testing.T, router http.Handler, bearer string, ok bool) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/playground/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if accepted := rec.Code == http.StatusOK; accepted != ok {
		t.Fatalf("the check says %v, the gateway answered %d %s", ok, rec.Code, rec.Body)
	}
}
