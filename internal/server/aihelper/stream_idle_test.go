package aihelper

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// pacedTurn is one scripted LLM turn sent the way a slow endpoint sends it:
// wait before the header, then each SSE line after gap, then silence for hang
// (until the caller gives up) when hang is set.
type pacedTurn struct {
	beforeHeader time.Duration
	gap          time.Duration
	lines        []string
	hang         bool
}

// pacedServer answers the n-th request with the n-th turn. Every handler
// returns once the caller's request ends, so a stall the client gives up on
// leaves nothing running.
func pacedServer(t *testing.T, turns ...pacedTurn) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read the body as an endpoint does: until it has, the server does not
		// notice the caller hanging up, and r.Context() never ends.
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		i := n
		n++
		mu.Unlock()
		if i >= len(turns) {
			http.Error(w, `{"error":{"message":"unexpected call"}}`, http.StatusInternalServerError)
			return
		}
		turn := turns[i]
		wait := func(d time.Duration) bool {
			select {
			case <-time.After(d):
				return true
			case <-r.Context().Done():
				return false
			}
		}
		if !wait(turn.beforeHeader) {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		for _, l := range turn.lines {
			if !wait(turn.gap) {
				return
			}
			_, _ = w.Write([]byte(frames(l)))
			w.(http.Flusher).Flush()
		}
		if turn.hang {
			<-r.Context().Done()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// slowReasoning is n reasoning chunks: a model thinking out loud, slowly.
func slowReasoning(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = `{"choices":[{"delta":{"reasoning_content":"."}}]}`
	}
	return out
}

func toolCallLines() []string {
	return append(slowReasoning(6),
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"get_gpu_topology","arguments":"{\"node_uuid\":\"n1\"}"}}]},"finish_reason":"tool_calls"}]}`,
		`[DONE]`)
}

func answerLines() []string {
	return append(slowReasoning(6),
		`{"choices":[{"delta":{"content":"Root cause"},"finish_reason":"stop"}]}`,
		`[DONE]`)
}

func idleRunner(srv *httptest.Server, idle time.Duration) *Runner {
	c := NewClient(Endpoint{BaseURL: srv.URL}, "127.0.0.1")
	c.idle = idle
	return NewRunner(c, newMockEnv())
}

// The reported failure: a first round that streamed for 110 of a 120 s
// budget, then a second round cut by the budget. With no answer deadline, a
// slow model that keeps sending finishes however long its rounds take in
// total - here each round runs several idle periods.
func TestRunStreamLetsASlowAnswerThatKeepsArrivingFinish(t *testing.T) {
	const idle = 150 * time.Millisecond
	srv := pacedServer(t,
		pacedTurn{gap: 60 * time.Millisecond, lines: toolCallLines()},
		pacedTurn{beforeHeader: 100 * time.Millisecond, gap: 60 * time.Millisecond, lines: answerLines()},
	)
	start := time.Now()
	res, err := idleRunner(srv, idle).RunStream(context.Background(), "sys", "seed", DefaultMaxSteps, Observer{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer != "Root cause" || res.Calls != 2 || len(res.Steps) != 1 {
		t.Fatalf("res = %+v", res)
	}
	if took := time.Since(start); took < 4*idle {
		t.Fatalf("the run took %s, not longer than several idle periods: the test does not show what it claims", took)
	}
}

// A second round whose upstream goes silent after its first chunk is given
// up after the idle period, as a stall - with the first round's work kept.
func TestRunStreamGivesUpOnASecondRoundThatGoesSilent(t *testing.T) {
	const idle = 150 * time.Millisecond
	srv := pacedServer(t,
		pacedTurn{gap: 60 * time.Millisecond, lines: toolCallLines()},
		pacedTurn{lines: slowReasoning(1), hang: true},
	)
	res, err := idleRunner(srv, idle).RunStream(context.Background(), "sys", "seed", DefaultMaxSteps, Observer{})
	var stalled *StalledError
	if !errors.Is(err, ErrStreamStalled) || !errors.As(err, &stalled) || stalled.Idle != idle {
		t.Fatalf("err = %v, want a stall after %s", err, idle)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a stall must not read as a cancellation or deadline: %v", err)
	}
	if res.Calls != 2 || len(res.Steps) != 1 {
		t.Fatalf("res = %+v, want the first round's tool call kept", res)
	}
}

// An endpoint that accepts the request and never sends a header is a stall
// too (a hung upstream behind a live TCP connection).
func TestChatStreamGivesUpOnAnUpstreamThatNeverAnswers(t *testing.T) {
	srv := pacedServer(t, pacedTurn{beforeHeader: time.Hour})
	c := NewClient(Endpoint{BaseURL: srv.URL}, "127.0.0.1")
	c.idle = 100 * time.Millisecond
	_, _, err := c.ChatStream(context.Background(), nil, nil, nil, nil)
	if !errors.Is(err, ErrStreamStalled) {
		t.Fatalf("err = %v, want a stall", err)
	}
	if !strings.Contains(err.Error(), "sent nothing for 100ms") {
		t.Fatalf("err = %q, want the silence named", err)
	}
}

// Keep-alive comments are the upstream saying it is still working (gateways
// send them while a model thinks without streaming its reasoning): they keep
// the call alive even when no data frame arrives for longer than the idle.
func TestChatStreamTreatsKeepAliveCommentsAsProgress(t *testing.T) {
	const idle = 150 * time.Millisecond
	lines := []string{}
	for range 8 {
		lines = append(lines, ": PROCESSING")
	}
	lines = append(lines, `{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`, `[DONE]`)
	srv := pacedServer(t, pacedTurn{gap: 60 * time.Millisecond, lines: lines})
	c := NewClient(Endpoint{BaseURL: srv.URL}, "127.0.0.1")
	c.idle = idle
	msg, _, err := c.ChatStream(context.Background(), nil, nil, nil, nil)
	if err != nil || msg.Content != "ok" {
		t.Fatalf("msg %+v err %v", msg, err)
	}
}

// The asker pressing stop (or going away) cancels the run at once, whatever
// the idle clock says, and reads as a cancellation, not a stall.
func TestRunStreamStopsWhenTheAskerCancels(t *testing.T) {
	srv := pacedServer(t, pacedTurn{lines: slowReasoning(1), hang: true})
	ctx, cancel := context.WithCancel(context.Background())
	reasoning := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		_, err := idleRunner(srv, time.Hour).RunStream(ctx, "sys", "seed", DefaultMaxSteps, Observer{
			Reasoning: func(string) {
				select {
				case reasoning <- struct{}{}:
				default:
				}
			},
		})
		done <- err
	}()
	<-reasoning
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrStreamStalled) {
			t.Fatalf("err = %v, want a cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not stop when its context was cancelled")
	}
}

func TestStreamIdleDefaultsWhenUnset(t *testing.T) {
	if got := NewClient(Endpoint{}).streamIdle(); got != StreamIdleTimeout {
		t.Fatalf("idle = %s, want %s", got, StreamIdleTimeout)
	}
}
