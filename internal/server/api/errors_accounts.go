package api

// The codes of an account's display name (ADR 0135).
const (
	// ErrorDisplayNameInvalid: display_name is missing, not valid UTF-8,
	// longer than {max} characters once trimmed, or holds a control
	// character.
	ErrorDisplayNameInvalid = "DISPLAY_NAME_INVALID"
	// ErrorDisplayNameSetByIdentitySource: the account is linked to an
	// external identity, whose source decides its display name; an
	// administrator can still change it.
	ErrorDisplayNameSetByIdentitySource = "DISPLAY_NAME_SET_BY_IDENTITY_SOURCE"
)

// The codes of account creation, password reset and the administrator role
// (ADR 0136 decision 1).
const (
	// ErrorUsernameInvalid: the username is outside the rule.
	ErrorUsernameInvalid = "USERNAME_INVALID"
	// ErrorOwnPasswordReset: an administrator reset its own password; it
	// changes it with the current one instead.
	ErrorOwnPasswordReset = "OWN_PASSWORD_RESET"
	// ErrorLocalAdminPasswordReset: another administrator reset a local
	// administrator's password.
	ErrorLocalAdminPasswordReset = "LOCAL_ADMIN_PASSWORD_RESET"
	// ErrorPlatformAdminRoleFixed: a role change in the default tenant, whose
	// administrators are the platform administrators.
	ErrorPlatformAdminRoleFixed = "PLATFORM_ADMIN_ROLE_FIXED"
)
