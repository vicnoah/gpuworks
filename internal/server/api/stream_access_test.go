package api

import (
	"database/sql/driver"
	"fmt"
	"net/http/httptest"
	"testing"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// failManagementSessionReads fails reads of the management_sessions table
// while armed, the way a replicated read fails during a leader change.
func failManagementSessionReads(t *testing.T, st *store.Store) func(bool) {
	t.Helper()
	armed := false
	const name = "api:fail_management_session_read"
	err := st.DB().Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if armed && tx.Statement.Table == "management_sessions" {
			tx.AddError(fmt.Errorf("injected leader change: %w", driver.ErrBadConn))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.DB().Callback().Query().Remove(name) })
	return func(on bool) { armed = on }
}

// A long-lived stream's re-check tells a refusal (the sign-in gone, the
// account disabled, the role short of the action) from a check the store
// could not answer, as the HTTP auth answers 401/403 against 503. The web
// terminal says which it was (TERMINAL_ACCESS_ENDED or _UNCHECKED).
func TestManagementStreamAccessTellsRefusalFromUnchecked(t *testing.T) {
	rig := newTokenRig(t)
	a := &apiHandlers{d: Deps{AuthSigner: rig.signer, Store: rig.st}}
	ask := func(bearer string, act auth.Action) streamAccess {
		req := httptest.NewRequest("GET", "/api/v1/nodes/n/terminal", nil)
		req.Header.Set("Authorization", "Bearer "+bearer)
		return a.managementStreamAccess(req, act)
	}
	member, err := managementSessionTestToken(t, rig.st, rig.signer, auth.Claims{Username: "stream-member", Role: "user"})
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := managementSessionTestToken(t, rig.st, rig.signer, auth.Claims{Username: "stream-disabled", Role: auth.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	gone, err := managementSessionTestToken(t, rig.st, rig.signer, auth.Claims{Username: "stream-gone", Role: auth.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	var u store.User
	if err := rig.st.DB().Where("username = ?", "stream-disabled").First(&u).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := rig.st.DisableUser(u.ID); err != nil {
		t.Fatal(err)
	}
	goneClaims, err := rig.signer.Verify(gone)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.st.DeleteManagementSession(goneClaims.SessionID); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name   string
		bearer string
		act    auth.Action
		want   streamAccess
	}{
		{"an admin's live session", rig.session, auth.ActionNodesTerminal, streamAllowed},
		{"a member asking for the terminal", member, auth.ActionNodesTerminal, streamRefused},
		{"a member on a stream that takes no action", member, auth.NoAction, streamAllowed},
		{"a session deleted (signed out, revoked)", gone, auth.ActionNodesTerminal, streamRefused},
		{"a disabled account's session", disabled, auth.ActionNodesTerminal, streamRefused},
		{"a bearer that is not a token", "not-a-token", auth.ActionNodesTerminal, streamRefused},
	} {
		if got := ask(c.bearer, c.act); got != c.want {
			t.Errorf("%s: access = %d, want %d", c.name, got, c.want)
		}
	}

	fail := failManagementSessionReads(t, rig.st)
	fail(true)
	if got := ask(rig.session, auth.ActionNodesTerminal); got != streamUnchecked {
		t.Fatalf("a live session the store could not read: access = %d, want unchecked (%d)", got, streamUnchecked)
	}
	fail(false)
	if got := ask(rig.session, auth.ActionNodesTerminal); got != streamAllowed {
		t.Fatalf("the same session once the store answers: access = %d, want allowed", got)
	}
}
