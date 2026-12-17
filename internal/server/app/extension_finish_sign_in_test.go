package app

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/accounts"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// FinishSignIn hands the finisher the outcome the core computed for the
// module's own source, and for any other outcome (another source's, the zero
// outcome, a source the module did not declare) logs one error naming both
// sources and hands it SERVICE_UNAVAILABLE without params, error or ticket
// (ADR 0135 decision 6).
//
//	go test -tags tenantguard ./internal/server/app -run TestFinishSignInFinishesOnlyItsOwnSourcesOutcome
func TestFinishSignInFinishesOnlyItsOwnSourcesOutcome(t *testing.T) {
	reg := accounts.NewRegistry(nil, "", nil)
	if err := reg.Declare("first", "acme"); err != nil {
		t.Fatal(err)
	}
	if err := reg.Declare("second", "beta"); err != nil {
		t.Fatal(err)
	}
	type finished struct {
		source, ticket, refusal string
		params                  map[string]any
		cause                   error
	}
	var got []finished
	set := &extensionSet{accounts: reg, finish: func(_ http.ResponseWriter, _ *http.Request, source, ticket, refusal string, params map[string]any, cause error) {
		got = append(got, finished{source, ticket, refusal, params, cause})
	}}
	var logs bytes.Buffer
	h := &Host{name: "first", log: slog.New(slog.NewTextHandler(&logs, nil)), reg: set}
	finish := func(source string, out accounts.SignInOutcome) finished {
		t.Helper()
		got = nil
		h.FinishSignIn(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x/first/callback", nil), source, out)
		if len(got) != 1 {
			t.Fatalf("finished %d times, want once", len(got))
		}
		return got[0]
	}

	cause := errors.New("state does not match")
	own, owned := reg.Refusal("first", "acme", cause)
	if !owned {
		t.Fatal("acme is not first's")
	}
	if f := finish("acme", own); f.source != "acme" || f.refusal != messages.ErrorIdentitySignInFailed || f.params["source"] != "acme" || f.cause != cause || logs.Len() != 0 {
		t.Fatalf("its own source's outcome = %+v, logged %q", f, logs.String())
	}

	others, _ := reg.Refusal("second", "beta", cause)
	for _, tc := range []struct {
		name, source string
		out          accounts.SignInOutcome
		outcomeSrc   string
	}{
		{"its outcome finished as another module's source", "beta", own, "acme"},
		{"another module's outcome", "acme", others, "beta"},
		{"the zero outcome", "acme", accounts.SignInOutcome{}, ""},
		{"an undeclared source", "gamma", accounts.SignInOutcome{}, ""},
	} {
		logs.Reset()
		f := finish(tc.source, tc.out)
		if f.refusal != messages.ErrorServiceUnavailable || f.ticket != "" || f.params != nil || f.cause != nil {
			t.Fatalf("%s = %+v, want SERVICE_UNAVAILABLE alone", tc.name, f)
		}
		lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
		outcomeSrc := tc.outcomeSrc
		if outcomeSrc == "" {
			outcomeSrc = `""` // as slog's text handler writes an empty value
		}
		want := fmt.Sprintf("source=%s outcome_source=%s", tc.source, outcomeSrc)
		if len(lines) != 1 || !strings.Contains(lines[0], "level=ERROR") || !strings.HasSuffix(lines[0], want) {
			t.Fatalf("%s logged %q, want one error ending %q", tc.name, logs.String(), want)
		}
	}
}
