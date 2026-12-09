//go:build linux && dqlite

package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A business generation's request set answers as a closed member: a
// request after the drain gets 503 with generation_changed, Retry-After and
// the refusal counted in the member's record. The agent's session and an
// upgraded connection are sessions: they do not hold the drain open.
func TestAGenerationsRequestSetAnswersAsAClosedMember(t *testing.T) {
	refusals := newBusinessRefusals()
	q := newGenerationRequests(refusals)
	q.Drain(time.Hour)
	reached := false
	rec := httptest.NewRecorder()
	q.Serve(rec, httptest.NewRequest(http.MethodGet, "/api/v1/nodes", nil),
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	if reached {
		t.Fatal("a request after the drain reached the generation")
	}
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get(businessRefusalHeader) != refusalGenerationChanged || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("status %d code %q Retry-After %q, want the coded 503", rec.Code, rec.Header().Get(businessRefusalHeader), rec.Header().Get("Retry-After"))
	}
	if got := refusals.snapshot()[refusalGenerationChanged]; got != 1 {
		t.Fatalf("%s counted %d times, want once", refusalGenerationChanged, got)
	}

	// Through the set: a session the generation admitted does not hold
	// its drain open.
	sessions := newGenerationRequests(refusals)
	entered := make(chan struct{})
	go sessions.Serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, agentConnectPath, nil),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-r.Context().Done()
		}))
	<-entered
	sessions.Drain(time.Hour)
	select {
	case <-sessions.Idle():
	case <-time.After(5 * time.Second):
		t.Fatal("an agent session held the generation's drain open")
	}

	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodGet, agentConnectPath, nil),
		func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/terminal", nil)
			r.Header.Set("Upgrade", "websocket")
			return r
		}(),
	} {
		if !sessionRequest(r) {
			t.Fatalf("%s (Upgrade %q) is not a session", r.URL.Path, r.Header.Get("Upgrade"))
		}
	}
	if sessionRequest(httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)) {
		t.Fatal("an inference request is a session, so it would not hold the drain open")
	}
}

// withinGeneration ends a request admitted by one business generation as
// soon as that generation's context ends, with no drain. A cut request that
// wrote nothing gets the closed member's answer.
func withinGeneration(generation context.Context, next http.Handler) http.Handler {
	q := newGenerationRequests(nil)
	context.AfterFunc(generation, func() { q.Drain(0) })
	return q.Handler(next)
}
