//go:build linux && dqlite && hamatrix

package cli

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// The tests in this file hold the request rules of the handover matrix to
// members that are plain HTTP servers, without a cluster: which answers a
// judged request is sent again on, and which it stops at.
//
//	go test -tags=dqlite,nosqlite3,hamatrix ./internal/server/cli -count=1 -run '^TestHandoverRequestRule'

// fakeMember is a member whose server answers with handler, counting the
// requests it read.
type fakeMember struct {
	*clusterServeMember
	reads atomic.Int64
}

func newFakeMember(t *testing.T, name string, handler http.HandlerFunc) *fakeMember {
	t.Helper()
	m := &fakeMember{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		m.reads.Add(1)
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	// A started command whose exit is never reported: the member runs.
	m.clusterServeMember = &clusterServeMember{name: name, http: strings.TrimPrefix(server.URL, "http://"), server: &exec.Cmd{}, exited: make(chan error, 1)}
	return m
}

func fakeCluster(members ...*fakeMember) *handoverCluster {
	c := &handoverCluster{token: "token"}
	for _, m := range members {
		c.members = append(c.members, m.clusterServeMember)
	}
	return c
}

// refusing answers 503 with a reason and a time to ask again.
func refusing(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set(proto.RefusalHeader, "not_leader")
	w.Header().Set("Retry-After", "1")
	w.WriteHeader(http.StatusServiceUnavailable)
}

// losingTheAnswer reads the request and drops the connection without an
// answer: the request may have been committed.
func losingTheAnswer(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
	}
}

// gatewayError answers status with the gateway's error body for code.
func gatewayError(status int, code string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"message":"no deployment serves model fresh","type":"invalid_request_error","code":"`+code+`","params":{"model":"fresh"}}}`+"\n")
	}
}

func serving(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"hi"}}]}`)
}

// A round where one member refuses with a reason and the next reads the
// POST and loses its answer must not send the POST again: the lost one may
// have been committed.
func TestHandoverRequestRuleALostPOSTAnswerIsNotSentAgain(t *testing.T) {
	for _, send := range []struct {
		name string
		do   func(c *handoverCluster) error
	}{
		{"judged", func(c *handoverCluster) error {
			return c.retryUnavailable(http.MethodPost, "/api/v1/x", map[string]any{}, 0, nil, 5*time.Second)
		}},
		{"setup", func(c *handoverCluster) error {
			return c.retrySetup(t.Logf, http.MethodPost, "/api/v1/x", map[string]any{}, 0, nil, 5*time.Second)
		}},
		{"api", func(c *handoverCluster) error {
			return c.apiWithin(http.MethodPost, "/api/v1/x", map[string]any{}, 0, nil, 5*time.Second)
		}},
	} {
		t.Run(send.name, func(t *testing.T) {
			refuser := newFakeMember(t, "refuser", refusing)
			loser := newFakeMember(t, "loser", losingTheAnswer(t))
			if err := send.do(fakeCluster(refuser, loser)); err == nil {
				t.Fatal("a POST whose answer was lost succeeded")
			}
			if n := loser.reads.Load(); n != 1 {
				t.Fatalf("the member that lost the POST's answer read it %d times, want 1", n)
			}
		})
	}
}

// A GET whose answer was lost is sent again: reading twice commits nothing.
func TestHandoverRequestRuleALostGETAnswerIsSentAgain(t *testing.T) {
	refuser := newFakeMember(t, "refuser", refusing)
	loser := newFakeMember(t, "loser", losingTheAnswer(t))
	_ = fakeCluster(refuser, loser).retryUnavailable(http.MethodGet, "/api/v1/x", nil, 0, nil, 3*time.Second)
	if n := loser.reads.Load(); n < 2 {
		t.Fatalf("the member that lost the GET's answer read it %d times, want it sent again", n)
	}
}

// The chat of a deployment created after the event is judged: every live
// member must serve it. A member that keeps answering MODEL_NOT_FOUND fails
// it even while another serves.
func TestHandoverRequestRuleAFreshDeploymentIsServedByEveryMember(t *testing.T) {
	stale := newFakeMember(t, "stale", gatewayError(http.StatusNotFound, "MODEL_NOT_FOUND"))
	server := newFakeMember(t, "server", serving)
	if err := fakeCluster(stale, server).freshChat(t.Logf, "key", "fresh", 3*time.Second); err == nil {
		t.Fatal("the fresh deployment's chat passed while one member never served it")
	}
	// It failed on the bound, after asking the stale member again, not on
	// its first answer.
	if n := stale.reads.Load(); n < 2 {
		t.Fatalf("the stale member was asked %d times, want it asked again until the bound", n)
	}
}

// A member whose routes lag answers MODEL_NOT_FOUND, then serves: that is
// sent again and passes once both serve.
func TestHandoverRequestRuleARouteLagIsWaitedOut(t *testing.T) {
	var lagged atomic.Int64
	lagging := newFakeMember(t, "lagging", func(w http.ResponseWriter, r *http.Request) {
		if lagged.Add(1) <= 2 {
			gatewayError(http.StatusNotFound, "MODEL_NOT_FOUND")(w, r)
			return
		}
		serving(w, r)
	})
	notReady := newFakeMember(t, "not-ready", func(w http.ResponseWriter, r *http.Request) {
		if lagged.Load() <= 1 {
			gatewayError(http.StatusServiceUnavailable, "MODEL_NOT_READY")(w, r)
			return
		}
		serving(w, r)
	})
	if err := fakeCluster(lagging, notReady).freshChat(t.Logf, "key", "fresh", 10*time.Second); err != nil {
		t.Fatalf("the route lag was not waited out: %v", err)
	}
}

// A bare 503 (no refusal header, no gateway route code) and any other
// answer end the fresh deployment's chat at once.
func TestHandoverRequestRuleAnyOtherAnswerEndsTheFreshChat(t *testing.T) {
	for _, h := range []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"bare 503", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }},
		{"500", gatewayError(http.StatusInternalServerError, "UPSTREAM_ERROR")},
		{"404 another code", gatewayError(http.StatusNotFound, "ROUTE_NOT_FOUND")},
	} {
		t.Run(h.name, func(t *testing.T) {
			bad := newFakeMember(t, "bad", h.handler)
			server := newFakeMember(t, "server", serving)
			start := time.Now()
			if err := fakeCluster(server, bad).freshChat(t.Logf, "key", "fresh", 10*time.Second); err == nil {
				t.Fatal("the fresh deployment's chat passed")
			}
			if took := time.Since(start); took > 3*time.Second {
				t.Fatalf("the chat was sent again for %s", took)
			}
			if n := bad.reads.Load(); n != 1 {
				t.Fatalf("the member read the chat %d times, want 1", n)
			}
		})
	}
}

// A POST is lost unless it got a whole answer, a refusal, a dial that
// failed or found no live member at all; those let setup go on waiting for a
// member instead of stopping at once. An answer whose body did not decode
// is lost: the POST may have been committed.
func TestHandoverRequestRuleOnlyAPOSTThatGotNoAnswerIsLost(t *testing.T) {
	noAnswer := &url.Error{Op: "Post", URL: "http://m/api/v1/x", Err: io.ErrUnexpectedEOF}
	dial := &url.Error{Op: "Post", URL: "http://m/api/v1/x", Err: &net.OpError{Op: "dial", Err: errors.New("connection refused")}}
	answered := &handoverStatusError{method: http.MethodPost, path: "/api/v1/x", member: "m", code: http.StatusInternalServerError}
	for _, tc := range []struct {
		name string
		err  error
		lost bool
	}{
		{"no answer", noAnswer, true},
		{"no answer beside a refusal", errors.Join(&handoverStatusError{code: http.StatusServiceUnavailable, refused: true}, noAnswer), true},
		{"no member is live", errNoMemberLive, false},
		{"an answer whose body did not decode", fmt.Errorf("POST /api/v1/x: %w: {\"id\":", io.ErrUnexpectedEOF), true},
		{"a dial that failed", dial, false},
		{"an answer", answered, false},
	} {
		if got := lostPOST(http.MethodPost, tc.err); got != tc.lost {
			t.Errorf("%s: lost = %v, want %v", tc.name, got, tc.lost)
		}
	}
	if lostPOST(http.MethodGet, noAnswer) {
		t.Error("a GET counted as a lost POST")
	}
}

// A 2xx answer whose body is cut part way fails to decode; the POST it
// answers may have been committed, so setup does not send it again.
func TestHandoverRequestRuleAPOSTWhoseAnswerBodyIsCutIsNotSentAgain(t *testing.T) {
	cut := newFakeMember(t, "cut", func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 201 Created\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"id\":")
		_ = buf.Flush()
	})
	c := fakeCluster(cut)
	var out struct {
		ID int `json:"id"`
	}
	start := time.Now()
	err := c.apiWithin(http.MethodPost, "/api/v1/deployments", map[string]any{}, http.StatusCreated, &out, 5*time.Second)
	if err == nil {
		t.Fatal("a POST whose answer was cut passed")
	}
	if !lostPOST(http.MethodPost, err) {
		t.Fatalf("a POST whose answer was cut is not lost: %v", err)
	}
	if n := cut.reads.Load(); n != 1 {
		t.Fatalf("the member read the POST %d times in %s, want 1", n, time.Since(start))
	}
}
