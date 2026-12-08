package dto

import "time"

// User is an account as an administrator manages it (ADR 0085, ADR 0100
// decision 1). The password hash is never part of any DTO. Everything about
// the account's state is the server's: the console shows it as it is.
type User struct {
	ID         uint       `json:"id"`
	Username   string     `json:"username"`
	Role       string     `json:"role"`        // admin | user
	LocalAdmin bool       `json:"local_admin"` // the floor of ADR 0071 decision 11
	Disabled   bool       `json:"disabled"`
	DisabledAt *time.Time `json:"disabled_at"`
	// State is enabled, locked or disabled; a disabled account that is also
	// locked is disabled.
	State string `json:"state"`
	// Lock is the lock in force, also on a disabled account; null when
	// there is none, an expired one included.
	Lock *UserLock `json:"lock"`
	// APIKeysActive is the number of the account's unrevoked API keys, and
	// APIKeysUsable whether they can call the gateway now: true for a
	// locked account, whose keys keep working, false for a disabled one.
	APIKeysActive int  `json:"api_keys_active"`
	APIKeysUsable bool `json:"api_keys_usable"`
	// Actions are the state changes the administrator can make now.
	Actions   UserActions `json:"actions"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}

// UserLock is an account's lock in force (ADR 0100 decision 2).
type UserLock struct {
	// Reason is admin (an administrator locked it), policy (a site rule) or
	// security (suspected leaked credentials).
	Reason   string    `json:"reason"`
	LockedAt time.Time `json:"locked_at"`
	// Until is when the lock ends by itself; null when it lasts until it is
	// unlocked.
	Until *time.Time `json:"until"`
}

// UserActions are the state changes open on an account now. can_disable and
// can_lock count the last local administrator who can sign in (ADR 0100
// decision 4); can_lock stays true on a locked account, which can be locked
// again with another reason or end; can_revoke_api_keys is true while
// api_keys_active is above 0.
type UserActions struct {
	CanLock          bool `json:"can_lock"`
	CanUnlock        bool `json:"can_unlock"`
	CanDisable       bool `json:"can_disable"`
	CanEnable        bool `json:"can_enable"`
	CanRevokeAPIKeys bool `json:"can_revoke_api_keys"`
}

// LockUserRequest is POST /api/v1/users/{id}/lock: reason is admin, policy
// or security; until, when given, is when the lock ends by itself and must
// be after now.
type LockUserRequest struct {
	Reason string     `json:"reason"`
	Until  *time.Time `json:"until,omitempty"`
}

// RevokedAPIKeys is POST /api/v1/users/{id}/revoke-api-keys: how many keys
// it revoked and the account after it.
type RevokedAPIKeys struct {
	Revoked int  `json:"revoked"`
	User    User `json:"user"`
}

// ExternalIdentity is one link from an account to an outside identity source
// (ADR 0085).
type ExternalIdentity struct {
	ID           uint       `json:"id"`
	Source       string     `json:"source"`
	Subject      string     `json:"subject"`
	CreatedAt    time.Time  `json:"created_at"`
	LastSignInAt *time.Time `json:"last_sign_in_at"`
}

// ExternalIdentityRequest links an account to (source, subject).
type ExternalIdentityRequest struct {
	Source  string `json:"source"`
	Subject string `json:"subject"`
}

// SignInOptions is GET /api/v1/auth/sign-in-options (ADR 0085 decision 6):
// how this server signs people in, for the sign-in page to render as is.
type SignInOptions struct {
	// LocalPassword is server.yaml's auth.local_password: "all", or
	// "local_admin" when only local administrators use the password form.
	LocalPassword string `json:"local_password"`
	// PasswordForm is how the sign-in page shows the password form: "shown",
	// or "folded" behind a local administrator's link when only local
	// administrators use a password and an identity source is offered.
	PasswordForm string `json:"password_form"`
	// Entries are the identity sources a user can sign in through now, in
	// the order the extensions offered them; empty for none.
	Entries []SignInEntry `json:"entries"`
	// Refusal is the refusal of this browser's last sign-in through an
	// identity source, for the sign-in page to show, from its one-time
	// cookie (ADR 0085 decision 6); absent when there is none.
	Refusal *ProductMessage `json:"refusal,omitempty"`
	// Notice says why the page offers most people no way in, when only
	// local administrators use a password and no identity source can sign
	// anyone in: IDENTITY_SOURCES_UNAVAILABLE when sources are
	// offered but withdrawn for now, IDENTITY_SOURCES_NOT_CONFIGURED when
	// none is offered at all; absent otherwise.
	Notice *ProductMessage `json:"notice,omitempty"`
}

// SignInEntry is one "sign in with ..." button: URL is the core's
// /api/v1/auth/sign-in/start for the source.
type SignInEntry struct {
	Source string `json:"source"`
	Label  string `json:"label"`
	Icon   string `json:"icon,omitempty"`
	URL    string `json:"url"`
}
