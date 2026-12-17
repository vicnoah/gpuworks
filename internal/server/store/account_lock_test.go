package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/bus"
)

// nextEvent is the next event of sub, or fails after a second.
func nextEvent(t *testing.T, sub *bus.Subscription) bus.Event {
	t.Helper()
	select {
	case ev := <-sub.C():
		return ev
	case <-time.After(time.Second):
		t.Fatal("no event")
		return bus.Event{}
	}
}

// noEvent fails when sub has an event within a short wait.
func noEvent(t *testing.T, sub *bus.Subscription) {
	t.Helper()
	select {
	case ev := <-sub.C():
		t.Fatalf("unexpected event %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

// A lock's input is checked before the account is read: a reason outside
// the set, an end not after now, then a missing account.
func TestLockUserChecksItsInput(t *testing.T) {
	st := openUserIdentitiesStore(t)
	u := insertUser(t, st, "ivy", "user", false)
	tenant := st.InTenant(DefaultTenantID)
	past := time.Now().Add(-time.Minute)
	for _, tc := range []struct {
		id     uint
		reason string
		until  *time.Time
		want   error
	}{
		{u.ID, "", nil, ErrStateReasonInvalid},
		{u.ID, "vacation", nil, ErrStateReasonInvalid},
		{u.ID, "Admin", nil, ErrStateReasonInvalid},
		{u.ID, LockReasonAdmin, &past, ErrLockUntilInvalid},
		{999999, "vacation", nil, ErrStateReasonInvalid},
		{999999, LockReasonAdmin, nil, ErrNotFound},
	} {
		if _, err := tenant.LockUser(tc.id, tc.reason, tc.until); !errors.Is(err, tc.want) {
			t.Errorf("lock %d %q %v = %v, want %v", tc.id, tc.reason, tc.until, err, tc.want)
		}
	}
	if _, err := tenant.UnlockUser(999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unlock a missing account = %v", err)
	}
	if got, err := st.UserByID(u.ID); err != nil || AccountStateOf(got, time.Now().UTC()).State != AccountEnabled {
		t.Fatalf("after the refused locks = %+v %v", got, err)
	}
}

// Locking ends the account's sessions at once, refuses its sign-in and its
// platform token (even one this process had cached), keeps its API key
// working, and announces the sessions and the new state after the commit.
// Locking again replaces the reason and end and keeps the start; unlocking
// restores everything, and unlocking again changes and announces nothing.
func TestLockAndUnlock(t *testing.T) {
	st := openUserIdentitiesStore(t)
	u := insertUser(t, st, "jo", "user", false)
	tenant := st.InTenant(DefaultTenantID)
	session, _, err := st.CreateManagementSession(u, time.Hour, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	key, err := st.InTenant(DefaultTenantID).CreateAPIKey("jo-key", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := st.InTenant(DefaultTenantID).CreatePlatformToken(u.ID, "jo-token", PlatformTokenWrite, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.VerifyPlatformToken(token); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ResolveAPIKey(key); err != nil {
		t.Fatal(err)
	}
	sessions := st.Bus.Subscribe(16, "management-session")
	defer sessions.Close()
	states := st.Bus.Subscribe(16, AccountStateTopic)
	defer states.Close()

	until := time.Now().Add(time.Hour).In(time.FixedZone("UTC+8", 8*3600))
	locked, err := tenant.LockUser(u.ID, LockReasonSecurity, &until)
	if err != nil {
		t.Fatal(err)
	}
	view := AccountStateOf(locked, time.Now().UTC())
	if view.State != AccountLocked || view.Lock.Reason != LockReasonSecurity || !view.Lock.Until.Equal(until) ||
		view.Lock.Until.Location() != time.UTC || !view.APIKeysUsable {
		t.Fatalf("locked account = %+v", view)
	}
	if ev := nextEvent(t, sessions); ev.Key != HashToken(session) || ev.Reason != "user-locked" {
		t.Fatalf("session event = %+v", ev)
	}
	if c, ok := AccountStateChangeOf(nextEvent(t, states)); !ok || c != (AccountStateChange{Tenant: DefaultTenantID, UserID: u.ID, State: AccountLocked}) {
		t.Fatalf("state event = %+v %v", c, ok)
	}
	if _, _, err := st.ManagementSessionByHash(HashToken(session)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session after the lock = %v, want ErrNotFound (deleted)", err)
	}
	if _, err := st.AuthenticateUser("jo", "gpuworks-test-password-2026"); !errors.Is(err, ErrAccountLocked) {
		t.Fatalf("sign-in after the lock = %v", err)
	}
	if _, _, err := st.VerifyPlatformToken(token); !errors.Is(err, ErrAccountLocked) {
		t.Fatalf("cached platform token after the lock = %v, want ErrAccountLocked", err)
	}
	if _, err := st.ResolveAPIKey(key); err != nil {
		t.Fatalf("API key after the lock = %v, want it to work", err)
	}

	// Locking again replaces the reason and end, keeps the start.
	relocked, err := tenant.LockUser(u.ID, LockReasonAdmin, nil)
	if err != nil {
		t.Fatal(err)
	}
	again := AccountStateOf(relocked, time.Now().UTC())
	if again.Lock.Reason != LockReasonAdmin || again.Lock.Until != nil || !again.Lock.Since.Equal(view.Lock.Since) {
		t.Fatalf("relocked = %+v, first %+v", again.Lock, view.Lock)
	}
	nextEvent(t, states)

	unlocked, err := tenant.UnlockUser(u.ID)
	if err != nil || AccountStateOf(unlocked, time.Now().UTC()).State != AccountEnabled {
		t.Fatalf("unlock = %+v %v", unlocked, err)
	}
	if c, ok := AccountStateChangeOf(nextEvent(t, states)); !ok || c.State != AccountEnabled {
		t.Fatalf("unlock event = %+v %v", c, ok)
	}
	if _, err := st.AuthenticateUser("jo", "gpuworks-test-password-2026"); err != nil {
		t.Fatalf("sign-in after the unlock = %v", err)
	}
	if _, _, err := st.VerifyPlatformToken(token); err != nil {
		t.Fatalf("token after the unlock = %v", err)
	}
	if _, err := tenant.UnlockUser(u.ID); err != nil {
		t.Fatal(err)
	}
	noEvent(t, states)

	// Clearing a lock that already ended changes no state and announces
	// nothing.
	ended := time.Now().UTC().Add(-time.Minute)
	lockRow(t, st, u.ID, ended.Add(-time.Hour), &ended, LockReasonPolicy)
	if cleared, err := tenant.UnlockUser(u.ID); err != nil || cleared.LockedAt != nil {
		t.Fatalf("unlock of an ended lock = %+v %v", cleared, err)
	}
	noEvent(t, states)
}

// A lock written by a member whose clock is ahead keeps the row valid when
// another member relocks it with an end before that start: the lock starts
// over at the relock, instead of the database refusing the write.
func TestARelockBeforeTheLocksStartStartsItOver(t *testing.T) {
	st := openUserIdentitiesStore(t)
	tenant := st.InTenant(DefaultTenantID)
	u := insertUser(t, st, "pia", "user", false)
	ahead := time.Now().UTC().Add(10 * time.Minute)
	lockRow(t, st, u.ID, ahead, nil, LockReasonAdmin)
	until := time.Now().UTC().Add(time.Minute)
	got, err := tenant.LockUser(u.ID, LockReasonSecurity, &until)
	if err != nil {
		t.Fatalf("relock with an end before the start = %v", err)
	}
	v := AccountStateOf(got, time.Now().UTC())
	if v.Lock == nil || !v.Lock.Since.Before(until) || v.Lock.Reason != LockReasonSecurity {
		t.Fatalf("relocked = %+v", v.Lock)
	}
	// An end after the start keeps the start.
	later := ahead.Add(time.Hour)
	again, err := tenant.LockUser(u.ID, LockReasonAdmin, &later)
	if err != nil || !AccountStateOf(again, time.Now().UTC()).Lock.Since.Equal(v.Lock.Since) {
		t.Fatalf("relock with an end after the start = %+v %v", again, err)
	}
}

// Lock and disable are independent (ADR 0100 decision 1): unlocking a
// disabled account leaves it disabled, enabling a locked one leaves it
// locked, and each change is announced with the state it leaves.
func TestLockAndDisableAreIndependent(t *testing.T) {
	st := openUserIdentitiesStore(t)
	u := insertUser(t, st, "kim", "user", false)
	tenant := st.InTenant(DefaultTenantID)
	states := st.Bus.Subscribe(16, AccountStateTopic)
	defer states.Close()
	state := func() AccountState {
		t.Helper()
		if c, ok := AccountStateChangeOf(nextEvent(t, states)); ok {
			return c.State
		}
		t.Fatal("unreadable event")
		return ""
	}
	if _, err := tenant.LockUser(u.ID, LockReasonPolicy, nil); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != AccountLocked {
		t.Fatalf("after the lock: %s", got)
	}
	if _, err := st.DisableUser(u.ID); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != AccountDisabled {
		t.Fatalf("after the disable: %s", got)
	}
	if _, err := st.AuthenticateUser("kim", "gpuworks-test-password-2026"); !errors.Is(err, ErrUserDisabled) {
		t.Fatalf("disabled and locked sign-in = %v, want ErrUserDisabled", err)
	}
	unlocked, err := tenant.UnlockUser(u.ID)
	if err != nil || AccountStateOf(unlocked, time.Now().UTC()).State != AccountDisabled {
		t.Fatalf("unlocked disabled account = %+v %v", unlocked, err)
	}
	if got := state(); got != AccountDisabled {
		t.Fatalf("after the unlock: %s", got)
	}
	if _, err := tenant.LockUser(u.ID, LockReasonPolicy, nil); err != nil {
		t.Fatal(err)
	}
	state()
	enabled, err := st.EnableUser(u.ID)
	if err != nil || AccountStateOf(enabled, time.Now().UTC()).State != AccountLocked {
		t.Fatalf("enabled locked account = %+v %v", enabled, err)
	}
	if got := state(); got != AccountLocked {
		t.Fatalf("after the enable: %s", got)
	}
	// A disable that changes nothing announces nothing.
	if _, err := st.EnableUser(u.ID); err != nil {
		t.Fatal(err)
	}
	noEvent(t, states)
}

// Locking is held to the same floor as disabling (ADR 0100 decision 4):
// the last local administrator who can sign in cannot be locked, not even
// by itself; with another one, it can, and then the other is the floor for
// both writes.
func TestTheLastLocalAdministratorCannotBeLocked(t *testing.T) {
	st := openUserIdentitiesStore(t)
	tenant := st.InTenant(DefaultTenantID)
	admin, err := st.AuthenticateUser("admin", "gpuworks-test-password-2026")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.LockUser(admin.ID, LockReasonAdmin, nil); !errors.Is(err, ErrLastLocalAdmin) {
		t.Fatalf("lock the only local admin = %v, want ErrLastLocalAdmin", err)
	}
	second := insertUser(t, st, "admin2", "admin", true)
	until := time.Now().Add(time.Hour)
	if _, err := tenant.LockUser(admin.ID, LockReasonAdmin, &until); err != nil {
		t.Fatalf("lock with another local admin = %v", err)
	}
	if _, err := tenant.LockUser(second.ID, LockReasonAdmin, nil); !errors.Is(err, ErrLastLocalAdmin) {
		t.Fatalf("lock the remaining one = %v, want ErrLastLocalAdmin", err)
	}
	if _, err := st.DisableUser(second.ID); !errors.Is(err, ErrLastLocalAdmin) {
		t.Fatalf("disable the remaining one = %v, want ErrLastLocalAdmin", err)
	}
	// The locked one is off the floor: locking it again changes nothing
	// the floor counts.
	if _, err := tenant.LockUser(admin.ID, LockReasonSecurity, nil); err != nil {
		t.Fatalf("relock a locked local admin = %v", err)
	}
}

// A connector locks and unlocks the accounts of its source with policy or
// security, never admin, never an administrator, and never over a lock an
// administrator wrote (ADR 0100 decisions 2 and 6).
func TestAConnectorLocksOnlyOrdinaryAccountsWithItsReasons(t *testing.T) {
	st := openUserIdentitiesStore(t)
	tenant := st.InTenant(DefaultTenantID)
	admin, err := st.AuthenticateUser("admin", "gpuworks-test-password-2026")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkIdentity(admin.ID, "acme", "boss"); err != nil {
		t.Fatal(err)
	}
	u, _, err := st.CreateExternalUser("lou", "acme", "corp:1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.LockLinkedAccount("acme", "corp:1", LockReasonAdmin, nil); !errors.Is(err, ErrStateReasonInvalid) {
		t.Fatalf("connector lock with admin = %v", err)
	}
	if _, err := tenant.LockLinkedAccount("acme", "corp:1", "vacation", nil); !errors.Is(err, ErrStateReasonInvalid) {
		t.Fatalf("connector lock with another reason = %v", err)
	}
	past := time.Now().Add(-time.Second)
	if _, err := tenant.LockLinkedAccount("acme", "corp:1", LockReasonPolicy, &past); !errors.Is(err, ErrLockUntilInvalid) {
		t.Fatalf("connector lock ending in the past = %v", err)
	}
	for _, write := range []func() error{
		func() error { _, err := tenant.LockLinkedAccount("acme", "boss", LockReasonSecurity, nil); return err },
		func() error { _, err := tenant.UnlockLinkedAccount("acme", "boss"); return err },
	} {
		if err := write(); !errors.Is(err, ErrProtectedAccount) {
			t.Fatalf("connector write on an administrator = %v", err)
		}
	}
	if _, err := tenant.LockLinkedAccount("acme", "nobody", LockReasonPolicy, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("connector lock of an unlinked identity = %v", err)
	}
	locked, err := tenant.LockLinkedAccount("acme", "corp:1", LockReasonSecurity, nil)
	if err != nil || locked.ID != u.ID || AccountStateOf(locked, time.Now().UTC()).State != AccountLocked {
		t.Fatalf("connector lock = %+v %v", locked, err)
	}
	if _, err := tenant.UnlockLinkedAccount("acme", "corp:1"); err != nil {
		t.Fatal(err)
	}
	if got, err := st.UserByID(u.ID); err != nil || AccountStateOf(got, time.Now().UTC()).State != AccountEnabled {
		t.Fatalf("after the connector's unlock = %+v %v", got, err)
	}

	// A lock an administrator wrote is the administrator's: the connector
	// can neither lift it nor replace it with its own.
	adminUntil := time.Now().Add(time.Hour)
	if _, err := tenant.LockUser(u.ID, LockReasonAdmin, &adminUntil); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.UnlockLinkedAccount("acme", "corp:1"); !errors.Is(err, ErrAdminLockInForce) || !errors.Is(err, ErrStateReasonInvalid) {
		t.Fatalf("connector unlock of an administrator's lock = %v", err)
	}
	soon := time.Now().Add(2 * time.Second)
	if _, err := tenant.LockLinkedAccount("acme", "corp:1", LockReasonPolicy, &soon); !errors.Is(err, ErrAdminLockInForce) {
		t.Fatalf("connector relock of an administrator's lock = %v", err)
	}
	got, err := st.UserByID(u.ID)
	if v := AccountStateOf(got, time.Now().UTC()); err != nil || v.Lock == nil || v.Lock.Reason != LockReasonAdmin || !v.Lock.Until.Equal(adminUntil) {
		t.Fatalf("the administrator's lock after the connector's attempts = %+v %v", v.Lock, err)
	}
	// Once the administrator's lock has ended, it is no lock: the connector
	// may lock again.
	lockRow(t, st, u.ID, time.Now().UTC().Add(-2*time.Hour), &past, LockReasonAdmin)
	if _, err := tenant.LockLinkedAccount("acme", "corp:1", LockReasonPolicy, nil); err != nil {
		t.Fatalf("connector lock after an administrator's lock ended = %v", err)
	}
}

// Revoking an account's keys revokes every unrevoked one in one write and
// answers how many; this process stops serving them at once, even from its
// cache, each revocation is announced, and the account's other keys are
// untouched. An account without keys revokes none; a missing one is
// ErrNotFound.
func TestRevokeUserAPIKeys(t *testing.T) {
	st := openUserIdentitiesStore(t)
	tenant := st.InTenant(DefaultTenantID)
	u := insertUser(t, st, "max", "user", false)
	other := insertUser(t, st, "ned", "user", false)
	first, err := st.InTenant(DefaultTenantID).CreateAPIKey("max-1", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.InTenant(DefaultTenantID).CreateAPIKey("max-2", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := st.InTenant(DefaultTenantID).CreateAPIKey("ned-1", other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.InTenant(DefaultTenantID).RevokeAPIKey(auth.PrefixOf(second)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ResolveAPIKey(first); err != nil {
		t.Fatal(err)
	}
	keys := st.Bus.Subscribe(16, "apikey")
	defer keys.Close()
	third, err := st.InTenant(DefaultTenantID).CreateAPIKey("max-3", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	nextEvent(t, keys) // the create
	got, n, err := tenant.RevokeUserAPIKeys(u.ID)
	if err != nil || n != 2 || got.ID != u.ID {
		t.Fatalf("revoke = %+v %d %v, want 2", got, n, err)
	}
	for i := 0; i < 2; i++ {
		if ev := nextEvent(t, keys); ev.Reason != "revoked" {
			t.Fatalf("event = %+v", ev)
		}
	}
	for _, k := range []string{first, third} {
		if _, err := st.ResolveAPIKey(k); !errors.Is(err, ErrInvalidAPIKey) {
			t.Fatalf("a revoked key = %v", err)
		}
	}
	if _, err := st.ResolveAPIKey(theirs); err != nil {
		t.Fatalf("another account's key = %v", err)
	}
	if _, n, err := tenant.RevokeUserAPIKeys(u.ID); err != nil || n != 0 {
		t.Fatalf("revoke again = %d %v, want 0", n, err)
	}
	if _, _, err := tenant.RevokeUserAPIKeys(999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoke for a missing account = %v", err)
	}
}

// An account_state event is read back as it was published; any other topic
// or a key or state it cannot read is not one.
func TestAccountStateChangeOf(t *testing.T) {
	for _, tc := range []struct {
		ev   bus.Event
		want AccountStateChange
		ok   bool
	}{
		{bus.Event{Topic: AccountStateTopic, Key: "1:42", Reason: "locked"}, AccountStateChange{Tenant: 1, UserID: 42, State: AccountLocked}, true},
		{bus.Event{Topic: AccountStateTopic, Key: "3:7", Reason: "disabled"}, AccountStateChange{Tenant: 3, UserID: 7, State: AccountDisabled}, true},
		{bus.Event{Topic: AccountStateTopic, Key: "1:42", Reason: "enabled"}, AccountStateChange{Tenant: 1, UserID: 42, State: AccountEnabled}, true},
		{bus.Event{Topic: "node", Key: "1:42", Reason: "locked"}, AccountStateChange{}, false},
		{bus.Event{Topic: AccountStateTopic, Key: "42", Reason: "locked"}, AccountStateChange{}, false},
		{bus.Event{Topic: AccountStateTopic, Key: "0:42", Reason: "locked"}, AccountStateChange{}, false},
		{bus.Event{Topic: AccountStateTopic, Key: "1:x", Reason: "locked"}, AccountStateChange{}, false},
		{bus.Event{Topic: AccountStateTopic, Key: "1:42", Reason: "frozen"}, AccountStateChange{}, false},
	} {
		if got, ok := AccountStateChangeOf(tc.ev); got != tc.want || ok != tc.ok {
			t.Errorf("%+v = %+v %v, want %+v %v", tc.ev, got, ok, tc.want, tc.ok)
		}
	}
}

// The views of a tenant's accounts: their keys counted in one grouped query
// that searches the user_id index and never sorts, the floor's actions, and
// a locked account's keys usable.
func TestAccountViewsCountKeysWithOneGroupedQuery(t *testing.T) {
	st := openUserIdentitiesStore(t)
	tenant := st.InTenant(DefaultTenantID)
	u := insertUser(t, st, "olga", "user", false)
	for _, name := range []string{"a", "b", "c"} {
		if _, err := st.InTenant(DefaultTenantID).CreateAPIKey(name, u.ID); err != nil {
			t.Fatal(err)
		}
	}
	revoked, err := st.InTenant(DefaultTenantID).CreateAPIKey("d", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.InTenant(DefaultTenantID).RevokeAPIKey(auth.PrefixOf(revoked)); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.LockUser(u.ID, LockReasonPolicy, nil); err != nil {
		t.Fatal(err)
	}
	users, err := tenant.ListUsers()
	if err != nil {
		t.Fatal(err)
	}
	views, err := tenant.AccountViews(users)
	if err != nil || len(views) != 2 {
		t.Fatalf("views = %+v %v", views, err)
	}
	admin, olga := views[0], views[1]
	if admin.APIKeysActive != 0 || admin.Actions != (AccountActions{}) || admin.State != AccountEnabled {
		t.Fatalf("the only local administrator = %+v, want no action open", admin)
	}
	if olga.APIKeysActive != 3 || !olga.APIKeysUsable || olga.State != AccountLocked ||
		olga.Actions != (AccountActions{Lock: true, Unlock: true, Disable: true, RevokeAPIKeys: true}) {
		t.Fatalf("olga = %+v", olga)
	}
	if views, err := tenant.AccountViews(nil); err != nil || len(views) != 0 {
		t.Fatalf("no accounts = %+v %v", views, err)
	}

	var plan []struct{ Detail string }
	if err := st.DB().Raw(`EXPLAIN QUERY PLAN SELECT user_id, COUNT(*) AS n FROM api_keys WHERE user_id IN (?, ?) AND revoked_at IS NULL GROUP BY user_id`,
		1, u.ID).Scan(&plan).Error; err != nil {
		t.Fatal(err)
	}
	var details []string
	for _, p := range plan {
		details = append(details, p.Detail)
	}
	joined := strings.Join(details, " | ")
	t.Logf("EXPLAIN QUERY PLAN: %s", joined)
	if !strings.Contains(joined, "idx_api_keys_user_id") || strings.Contains(joined, "TEMP B-TREE") {
		t.Fatalf("key count plan %q, want the user_id index and no sort", joined)
	}
}
