package extmodule

import (
	"net/http"
	"net/url"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// Host.FinishSignIn writes only what the core computed (ADR 0135 decision 6):
// an outcome of Accounts().Outcome signs the browser in as CompleteSignIn
// does; finished as another module's source, even an outcome holding a ticket
// the core issued is refused as SERVICE_UNAVAILABLE naming no source, and the
// browser holds no session; the zero outcome, the only one a module can make
// itself, is SERVICE_UNAVAILABLE too.
//
//	go test -tags tenantguard ./internal/testenv/extmodule -run TestFinishSignInKeepsTheCoresChecks
func TestFinishSignInKeepsTheCoresChecks(t *testing.T) {
	first := newFakeIdentity("fakeid", "acme")
	second := newFakeIdentity("otherid", "beta")
	second.sharesFeatures = true
	e := testenv.NewOnDiskConfigured(t, func(cfg *app.Config) {
		cfg.Extensions = app.Extensions{Modules: []app.Module{first, second}}
	})

	c, status, location := signInAs(t, e, url.Values{"finish_as": {"acme"}, "subject": {"corp:1"}, "username": {"erin"}})
	if status != http.StatusFound || location != "/" || !signedIn(t, e, c) {
		t.Fatalf("finishing its own source's outcome = %d %q", status, location)
	}

	for _, tc := range []struct {
		name  string
		query url.Values
		code  string
	}{
		{"another module's source", url.Values{"finish_as": {"beta"}, "subject": {"corp:2"}, "username": {"frank"}}, messages.ErrorServiceUnavailable},
		{"the zero outcome", url.Values{"zero_outcome": {"1"}}, messages.ErrorServiceUnavailable},
	} {
		c, status, location := signInAs(t, e, tc.query)
		if status != http.StatusFound || location != "/login" {
			t.Fatalf("%s = %d %q, want the sign-in page", tc.name, status, location)
		}
		if code, params := refusalOf(t, e, c); code != tc.code || len(params) != 0 {
			t.Fatalf("%s: the sign-in page shows %q %v, want %s without params", tc.name, code, params, tc.code)
		}
		if signedIn(t, e, c) {
			t.Fatalf("%s signed the browser in", tc.name)
		}
	}
}
