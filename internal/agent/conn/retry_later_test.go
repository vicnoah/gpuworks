package conn

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// closedMemberAnswer writes what a member whose business is closed answers
// an agent's connect, header for header (app.answerNotReady after
// businessRefusals.mark): no-store, the refusal code, Retry-After unless
// retryAfter is "" (an older server), and http.Error's plain-text body.
func closedMemberAnswer(w http.ResponseWriter, code, retryAfter string) {
	w.Header().Set(proto.RefusalHeader, code)
	w.Header().Set("Cache-Control", "no-store")
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	http.Error(w, "member business service is not ready", http.StatusServiceUnavailable)
}

// dialOnce runs one ctrl connect against handler and returns its error.
func dialOnce(t *testing.T, handler http.HandlerFunc) error {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c := New(Credentials{ServerURL: srv.URL, NodeUUID: "node-1", NodeToken: "secret"}, nil, nil, capabilityProber{}, slog.Default())
	return c.Run(t.Context())
}

func noSpread(int64) int64 { return 0 }

func fullSpread(n int64) int64 { return n - 1 }

// What the server answers a connect decides whether the agent waits what
// the server said or keeps its backoff. Each answer is a real dial against
// a server that answers it.
func TestConnectRefusalSaysWhenToComeBack(t *testing.T) {
	cases := []struct {
		name    string
		answer  http.HandlerFunc
		later   bool
		after   time.Duration
		refusal string
	}{
		{"closed member", func(w http.ResponseWriter, _ *http.Request) {
			closedMemberAnswer(w, "no_business_generation", "2")
		}, true, 2 * time.Second, "no_business_generation"},
		{"cluster upgrade", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(proto.RefusalHeader, "cluster_upgrade")
			w.Header().Set("Retry-After", "5")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"the control-plane cluster is being upgraded; the request was not processed","code":"CLUSTER_UPGRADE_IN_PROGRESS"}`))
		}, true, 5 * time.Second, "cluster_upgrade"},
		{"older server: refusal code, no Retry-After", func(w http.ResponseWriter, _ *http.Request) {
			closedMemberAnswer(w, "proof_expired", "")
		}, true, 2 * time.Second, "proof_expired"},
		{"entry layer: 429 with Retry-After", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "3")
			http.Error(w, "slow down", http.StatusTooManyRequests)
		}, true, 3 * time.Second, ""},
		{"Retry-After as a date", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", time.Now().Add(time.Hour).UTC().Format(http.TimeFormat))
			http.Error(w, "later", http.StatusServiceUnavailable)
		}, true, 0, ""},
		{"a proxy's refusal text", func(w http.ResponseWriter, _ *http.Request) {
			closedMemberAnswer(w, "Backend Down <b>", "1")
		}, true, time.Second, "other"},
		{"revoked member: the state does not pass by itself", func(w http.ResponseWriter, _ *http.Request) {
			closedMemberAnswer(w, proto.RefusalMemberRevoked, "")
		}, false, 0, ""},
		{"identity conflict, even with a Retry-After", func(w http.ResponseWriter, _ *http.Request) {
			closedMemberAnswer(w, proto.RefusalIdentityConflict, "2")
		}, false, 0, ""},
		{"member on a version that is not current", func(w http.ResponseWriter, _ *http.Request) {
			closedMemberAnswer(w, proto.RefusalTargetNotCurrent, "2")
		}, false, 0, ""},
		{"bare 503 says nothing about when", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "server is stopping", http.StatusServiceUnavailable)
		}, false, 0, ""},
		{"unreadable Retry-After alone", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "soon")
			http.Error(w, "later", http.StatusServiceUnavailable)
		}, false, 0, ""},
		{"502 with Retry-After", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "2")
			http.Error(w, "bad gateway", http.StatusBadGateway)
		}, false, 0, ""},
		{"authentication refusal", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "2")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}, false, 0, ""},
		{"listener does not serve agents", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "not served on this address", http.StatusNotFound)
		}, false, 0, ""},
	}
	// The answers that say nothing from the control plane: an entry layer's
	// own 5xx, with neither header. Every other answer is the control plane
	// speaking, refusing or asking the agent back.
	unanswered := map[string]bool{"bare 503 says nothing about when": true, "unreadable Retry-After alone": true}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := dialOnce(t, tc.answer)
			if err == nil {
				t.Fatal("a refused connect returned no error")
			}
			if got := connectionReason(err); got != "ws_upgrade" {
				t.Fatalf("reason = %q, want ws_upgrade (err %v)", got, err)
			}
			var later *RetryLaterError
			if got := errors.As(err, &later); got != tc.later {
				t.Fatalf("come back later = %v, want %v (err %v)", got, tc.later, err)
			}
			_, ok := RetryLaterDelay(err)
			if ok != tc.later {
				t.Fatalf("RetryLaterDelay ok = %v, want %v", ok, tc.later)
			}
			if got := ControlPlaneAnswered(err); got == unanswered[tc.name] {
				t.Fatalf("ControlPlaneAnswered = %v, want %v (err %v)", got, !unanswered[tc.name], err)
			}
			if !tc.later {
				var refused *AnsweredRefusalError
				if errors.As(err, &refused) && (refused.Error() == "" || refused.Status < 400) {
					t.Fatalf("answered refusal %+v", refused)
				}
				return
			}
			if later.Error() == "" {
				t.Fatal("a come-back-later error has no text")
			}
			if tc.name == "Retry-After as a date" {
				if later.After < 59*time.Minute {
					t.Fatalf("Retry-After an hour from now read as %v", later.After)
				}
			} else if later.After != tc.after {
				t.Fatalf("After = %v, want %v", later.After, tc.after)
			}
			if later.Refusal != tc.refusal {
				t.Fatalf("Refusal = %q, want %q", later.Refusal, tc.refusal)
			}
		})
	}
}

// A connect that never got an answer keeps the backoff: the network, TLS and
// a dial cut short say nothing about when the server will answer.
func TestConnectWithoutAnAnswerKeepsTheBackoff(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // nothing listens: connection refused
	c := New(Credentials{ServerURL: "http://" + addr, NodeUUID: "node-1", NodeToken: "secret"}, nil, nil, capabilityProber{}, slog.Default())
	refused := c.Run(t.Context())
	if refused == nil {
		t.Fatal("a connect to a closed port returned no error")
	}
	cut := dialOnce(t, func(w http.ResponseWriter, _ *http.Request) {
		// The member went away mid-answer.
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	})
	tlsSrv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(tlsSrv.Close)
	untrusted := New(Credentials{ServerURL: tlsSrv.URL, NodeUUID: "node-1", NodeToken: "secret"}, nil, nil, capabilityProber{}, slog.Default())
	tlsErr := untrusted.Run(t.Context())
	for name, err := range map[string]error{"connection refused": refused, "connection cut": cut, "untrusted certificate": tlsErr} {
		if err == nil {
			t.Fatalf("%s: no error", name)
		}
	}
	for name, err := range map[string]error{
		"connection refused": refused, "connection cut": cut, "untrusted certificate": tlsErr,
		"timeout": context.DeadlineExceeded, "cancelled": context.Canceled, "none": nil,
		"handshake reject": &connectionFailure{reason: "bad_token", cause: &RejectError{Reason: proto.RejectBadToken}},
	} {
		if d, ok := RetryLaterDelay(err); ok {
			t.Errorf("%s: RetryLaterDelay = %v, want the caller's backoff (err %v)", name, d, err)
		}
		if name != "handshake reject" && ControlPlaneAnswered(err) {
			t.Errorf("%s: the control plane answered, want no answer (err %v)", name, err)
		}
	}
}

// The wait is the server's Retry-After, held to the floor and the ceiling,
// plus up to half of that: at the ceiling too, so a fleet asked to wait long
// does not come back in lockstep.
func TestRetryLaterDelayFloorCeilingAndSpread(t *testing.T) {
	refused := func(after time.Duration) error {
		return &connectionFailure{reason: "ws_upgrade", cause: &RetryLaterError{Status: 503, After: after, err: errors.New("503")}}
	}
	for _, tc := range []struct {
		after    time.Duration
		min, max time.Duration
	}{
		{2 * time.Second, 2 * time.Second, 3 * time.Second},
		{5 * time.Second, 5 * time.Second, 7500 * time.Millisecond},
		{0, retryLaterFloor, 1500 * time.Millisecond},                      // 0, or a date gone by
		{100 * time.Millisecond, retryLaterFloor, 1500 * time.Millisecond}, // below the floor
		{9 * time.Second, 9 * time.Second, 13500 * time.Millisecond},
		{10 * time.Second, retryLaterCeiling, 15 * time.Second},
		{time.Hour, retryLaterCeiling, 15 * time.Second}, // a proxy asking for an hour
	} {
		low, ok := retryLaterDelay(refused(tc.after), noSpread)
		high, _ := retryLaterDelay(refused(tc.after), fullSpread)
		if !ok || low != tc.min || high != tc.max {
			t.Errorf("Retry-After %v: wait %v-%v (ok %v), want %v-%v", tc.after, low, high, ok, tc.min, tc.max)
		}
	}
	if _, ok := retryLaterDelay(errors.New("connection refused"), noSpread); ok {
		t.Fatal("a plain error asked to come back later")
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 4, 3, 23, 40, 0, time.UTC)
	for value, want := range map[string]struct {
		d  time.Duration
		ok bool
	}{
		"2": {2 * time.Second, true}, " 5 ": {5 * time.Second, true}, "0": {0, true},
		"9999999999999999": {retryLaterCeiling + time.Second, true},
		"-1":               {0, false}, "": {0, false}, "soon": {0, false},
		now.Add(3 * time.Second).Format(http.TimeFormat): {3 * time.Second, true},
		now.Add(-time.Minute).Format(http.TimeFormat):    {0, true},
	} {
		if d, ok := parseRetryAfter(value, now); d != want.d || ok != want.ok {
			t.Errorf("parseRetryAfter(%q) = %v, %v; want %v, %v", value, d, ok, want.d, want.ok)
		}
	}
}

// A ctrl connect refused while the control plane starts, then served: the
// refusal says when to come back, and the next connect registers.
func TestCtrlConnectRefusedThenServed(t *testing.T) {
	s := &laneTestServer{}
	var mu sync.Mutex
	refusals := 1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		refuse := refusals > 0
		refusals--
		mu.Unlock()
		if refuse {
			closedMemberAnswer(w, "no_business_generation", "2")
			return
		}
		s.handle(w, r)
	}))
	t.Cleanup(srv.Close)
	creds := Credentials{ServerURL: srv.URL, NodeUUID: "node-1", NodeToken: "secret"}
	err := New(creds, nil, nil, capabilityProber{}, slog.Default()).Run(t.Context())
	d, ok := RetryLaterDelay(err)
	if !ok || d < 2*time.Second || d > 3*time.Second {
		t.Fatalf("after the refusal: wait %v (ok %v), want 2-3s; err %v", d, ok, err)
	}
	registered := make(chan string, 1)
	onReg := func(uuid, _ string) error {
		registered <- uuid
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- New(creds, onReg, nil, capabilityProber{}, slog.Default()).Run(ctx) }()
	select {
	case uuid := <-registered:
		if uuid != "node-1" {
			t.Fatalf("registered as %q", uuid)
		}
	case err := <-done:
		t.Fatalf("the connect after the refusal ended without registering: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the connect after the refusal did not register")
	}
	// Registered arrives before the server hello: cancelling now would cut
	// the handshake. The connection is up once the agent sends its first
	// message after the handshake (its node status), which the server sees.
	waitFor(t, "the agent's first message after the handshake", func() bool {
		ctrl, _ := s.kinds()
		return len(ctrl) > 0
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run after cancel = %v, want nil", err)
	}
}
