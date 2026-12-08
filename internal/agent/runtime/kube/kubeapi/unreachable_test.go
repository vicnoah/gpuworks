package kubeapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Unreachable separates an API server that could not be reached, or said it
// is unavailable, from one that answered and refused: the first passes with
// time, the second needs someone to change the cluster or the node. A
// certificate the pod does not trust is the second kind, though the request
// fails in the transport.
func TestUnreachableTellsANoAnswerFromARefusal(t *testing.T) {
	status := func(code int) *Client {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, fmt.Sprintf(`{"kind":"Status","code":%d,"reason":"X","message":"m"}`, code))
		}))
		t.Cleanup(srv.Close)
		return New(srv.URL, func() (string, error) { return "tok", nil }, srv.Client())
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	refused := New(closedURL, func() (string, error) { return "tok", nil }, http.DefaultClient)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(slow.Close)
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(untrusted.Close)
	noToken := New(closedURL, func() (string, error) { return "", errors.New("token file missing") }, http.DefaultClient)

	timeout, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"connection refused", refused.Get(context.Background(), NodePath("n"), &Node{}), true},
		{"no answer within the attempt", New(slow.URL, nil, slow.Client()).Get(timeout, NodePath("n"), &Node{}), true},
		{"503 from the API server", status(http.StatusServiceUnavailable).Get(context.Background(), NodePath("n"), &Node{}), true},
		{"500 from the API server", status(http.StatusInternalServerError).Get(context.Background(), NodePath("n"), &Node{}), true},
		{"429 from the API server", status(http.StatusTooManyRequests).Get(context.Background(), NodePath("n"), &Node{}), true},
		{"403 from the API server", status(http.StatusForbidden).Get(context.Background(), NodePath("n"), &Node{}), false},
		{"404 from the API server", status(http.StatusNotFound).Get(context.Background(), NodePath("n"), &Node{}), false},
		{"certificate the pod does not trust", New(untrusted.URL, nil, &http.Client{}).Get(context.Background(), NodePath("n"), &Node{}), false},
		{"no service account token", noToken.Get(context.Background(), NodePath("n"), &Node{}), false},
		{"wrapped refusal", fmt.Errorf("read the agent's node: %w", refused.Get(context.Background(), NodePath("n"), &Node{})), true},
		{"no error", nil, false},
	}
	for _, c := range cases {
		if got := Unreachable(c.err); got != c.want {
			t.Errorf("%s: Unreachable(%v) = %v, want %v", c.name, c.err, got, c.want)
		}
	}
}
