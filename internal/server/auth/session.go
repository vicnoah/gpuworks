package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"
	"time"
)

// SessionPolicy bounds inactivity and the total lifetime of a management login.
type SessionPolicy struct {
	IdleTimeout time.Duration
	MaxLifetime time.Duration
	// Proxies may supply the browser origin through forwarded host and
	// protocol headers; nil trusts nobody.
	Proxies *ProxyTrust
	// TrustedOrigins are validated console origins for browsers without Fetch Metadata.
	TrustedOrigins []string
	// Cookie names the management session cookie; empty is the default.
	Cookie string
	// LocalPassword says who may sign in with a local password: LocalPasswordAll
	// (the default) or LocalPasswordLocalAdmin, where only the local
	// administrators may (ADR 0085 decision 8). It travels with the session
	// policy because it is the same sign-in policy.
	LocalPassword string
}

// Who may sign in with a local password.
const (
	LocalPasswordAll        = "all"
	LocalPasswordLocalAdmin = "local_admin"
)

// Normalized supplies safe defaults for callers that do not configure sessions.
func (p SessionPolicy) Normalized() SessionPolicy {
	if p.LocalPassword == "" {
		p.LocalPassword = LocalPasswordAll
	}
	if p.IdleTimeout <= 0 {
		p.IdleTimeout = 24 * time.Hour
	}
	if p.MaxLifetime <= 0 {
		p.MaxLifetime = 7 * 24 * time.Hour
	}
	return p
}

// ManagementOrigin is the outcome for a browser management request. The two
// origins contain only a scheme and authority, so they can be logged safely.
type ManagementOrigin struct {
	Browser, Observed string
	Allowed, Secure   bool
}

// CheckManagementOrigin evaluates the browser and transport evidence for a management write.
func (p SessionPolicy) CheckManagementOrigin(r *http.Request) ManagementOrigin {
	observed := p.Proxies.Origin(r)
	result := ManagementOrigin{Observed: WebOrigin(observed), Secure: r.TLS != nil || strings.HasPrefix(observed, "https://")}
	origins, sites := r.Header.Values("Origin"), r.Header.Values("Sec-Fetch-Site")
	if len(origins) == 1 {
		result.Browser = WebOrigin(origins[0])
	}
	site := r.Header.Get("Sec-Fetch-Site")
	if len(sites) > 1 || strings.Contains(site, ",") || site == "cross-site" || site == "same-site" {
		return result
	}
	if len(origins) == 0 {
		result.Allowed = true // Non-browser clients need no Origin.
		return result
	}
	if result.Browser == "" {
		return result
	}
	// Both sides use the same scheme, host and effective port as the diagnostic.
	result.Allowed = result.Browser == result.Observed
	if !result.Allowed && p.Proxies.browserBehindProxy(r) {
		result.Allowed = site == "same-origin" || len(sites) == 0 && slices.Contains(p.TrustedOrigins, result.Browser)
	}
	if result.Allowed && strings.HasPrefix(result.Browser, "https://") {
		result.Secure = true
	}
	return result
}

// SessionRef names a management session in the logs without revealing it: a
// short digest of the session's token hash (the key management_sessions
// stores), prefixed "s:". It is neither the cookie nor the hash, and cannot
// be turned back into either, so a log reader can match a write to the
// sign-in that opened its session (both lines carry the same reference) but
// cannot use the session; an operator with the database can still map a
// reference to its management_sessions row by recomputing it. A platform token is named by its
// prefix instead, the identifier the console already lists it under.
func SessionRef(tokenHash string) string {
	sum := sha256.Sum256([]byte("gpuworks session ref\x00" + tokenHash))
	return "s:" + hex.EncodeToString(sum[:6])
}
