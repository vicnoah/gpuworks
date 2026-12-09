package requestdrain

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const (
	testRefusalHeader = "X-Refusal"
	testRefusalCode   = "drained"
)

// newTestSet is a set whose owner answers a refusal with a
// code header, Retry-After and 503; /session is a session.
func newTestSet() *Set {
	return New(func(r *http.Request) bool { return r.URL.Path == "/session" }, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(testRefusalHeader, testRefusalCode)
		w.Header().Set("Retry-After", "1")
		http.Error(w, "not ready", http.StatusServiceUnavailable)
	})
}

// TestDrainIsIdempotentAndCloses pins the drain's state machine
// (GWKS-801 review): admission closes once the drain starts, the
// idle signal fires exactly once however many requests leave or drain is
// called again, and a request that arrives after the drain is refused rather
// than admitted (a second close used to panic).
func TestDrainIsIdempotentAndCloses(t *testing.T) {
	t.Run("drain with nothing admitted closes at once and refuses later admissions", func(t *testing.T) {
		q := newTestSet()
		q.Drain(time.Hour)
		q.Drain(time.Hour)
		q.Drain(0)
		if q.enter() {
			t.Fatal("a request admitted after the drain started")
		}
		select {
		case <-q.idle:
		default:
			t.Fatal("nothing was admitted, but the drain did not see the set idle")
		}
	})

	t.Run("requests that leave after the drain starts close the drain once", func(t *testing.T) {
		q := newTestSet()
		for range 2 {
			if !q.enter() {
				t.Fatal("a request before the drain was refused")
			}
		}
		q.Drain(time.Hour)
		q.leave()
		select {
		case <-q.idle:
			t.Fatal("idle announced while a request is still admitted")
		default:
		}
		q.leave()
		select {
		case <-q.idle:
		default:
			t.Fatal("the last admitted request left but the drain did not see idle")
		}
		// A later admission is refused; leaving it again would not reclose.
		if q.enter() {
			t.Fatal("a request admitted after the drain")
		}
	})

	t.Run("a refused request gets the owner's answer, not the handler", func(t *testing.T) {
		q := newTestSet()
		q.Drain(0)
		reached := false
		h := q.Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/nodes", nil))
		if reached {
			t.Fatal("a request after the drain reached the business handler")
		}
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status %d, want the coded 503", rec.Code)
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Fatal("the refusal is not the owner's answer")
		}
	})

	t.Run("a cut refusal keeps the headers set before the handler ran", func(t *testing.T) {
		q := newTestSet()
		h := q.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Handler", "dropped")
			q.Cut()
			<-r.Context().Done()
		}))
		rec := httptest.NewRecorder()
		rec.Header().Set("X-Outer", "kept")
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/chat/completions", nil))
		if got := rec.Header().Get("X-Outer"); got != "kept" {
			t.Fatalf("the refusal dropped the outer header: %q", got)
		}
		if got := rec.Header().Get("X-Handler"); got != "" {
			t.Fatalf("the refusal kept the handler's header: %q", got)
		}
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
			t.Fatalf("status %d with Retry-After %q, want the coded 503", rec.Code, rec.Header().Get("Retry-After"))
		}
	})

	t.Run("a handler that returns before the cut keeps its answer", func(t *testing.T) {
		q := newTestSet()
		var out *response
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			out = w.(*response)
		})
		rec := httptest.NewRecorder()
		q.Serve(rec, httptest.NewRequest(http.MethodGet, "/api/v1/nodes", nil), h)
		// The cut lands after serve marked the response started.
		out.markCut()
		out.finish(func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) })
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: a request that had already returned was refused", rec.Code)
		}
	})
}

// A request a caller dispatches through ServeIn holds the drain open while
// it runs, and once the drain starts it is refused with the owner's answer
// rather than reaching the handler; with no set open it is served as it is.
func TestServeInCountsTowardTheDrain(t *testing.T) {
	q := newTestSet()
	admitted := func() *Set { return q }
	entered, release := make(chan struct{}), make(chan struct{})
	served := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		ServeIn(admitted, rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil),
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				<-release
				w.WriteHeader(http.StatusOK)
			}))
		served <- rec.Code
	}()
	<-entered
	q.Drain(time.Hour)
	select {
	case <-q.idle:
		t.Fatal("the drain saw the set idle while a request runs")
	default:
	}

	reached := false
	rec := httptest.NewRecorder()
	ServeIn(admitted, rec, httptest.NewRequest(http.MethodGet, "/api/v1/nodes", nil),
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	if reached {
		t.Fatal("a request after the drain started reached the handler")
	}
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get(testRefusalHeader) != testRefusalCode || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("status %d code %q Retry-After %q, want the coded 503", rec.Code, rec.Header().Get(testRefusalHeader), rec.Header().Get("Retry-After"))
	}

	close(release)
	if code := <-served; code != http.StatusOK {
		t.Fatalf("the admitted request got %d", code)
	}
	select {
	case <-q.idle:
	case <-time.After(5 * time.Second):
		t.Fatal("the drain did not see idle after the request left")
	}
	select {
	case <-q.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the drain did not cut after the set went idle")
	}

	// With no set open, a request is served as it is.
	reached = false
	ServeIn(func() *Set { return nil }, httptest.NewRecorder(),
		httptest.NewRequest(http.MethodGet, "/api/v1/nodes", nil),
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	if !reached {
		t.Fatal("with no set open the request was not served")
	}
}

// A session neither holds the drain open nor gets an answer once cut: while
// a request keeps the drain open the session runs on; when that request
// leaves, the drain sees the set idle although the session still runs, and
// its cut ends the session without the refusal.
func TestASessionIsEndedByTheCutWithoutHoldingTheDrain(t *testing.T) {
	q := newTestSet()
	sessionIn, sessionEnded := make(chan struct{}), make(chan struct{})
	sessionRec := httptest.NewRecorder()
	go func() {
		defer close(sessionEnded)
		q.Serve(sessionRec, httptest.NewRequest(http.MethodGet, "/session", nil), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(sessionIn)
			<-r.Context().Done()
		}))
	}()
	requestIn, release, requestDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(requestDone)
		q.Serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(requestIn)
			<-release
		}))
	}()
	<-sessionIn
	<-requestIn
	q.Drain(time.Hour)
	select {
	case <-q.Idle():
		t.Fatal("the set was idle while an admitted request runs")
	case <-sessionEnded:
		t.Fatal("the session ended while the drain still waits")
	default:
	}
	close(release)
	<-requestDone
	for name, done := range map[string]<-chan struct{}{"idle": q.Idle(), "cut": q.Done(), "session end": sessionEnded} {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("no %s after the last admitted request left, though a session still ran", name)
		}
	}
	if sessionRec.Header().Get(testRefusalHeader) != "" {
		t.Fatal("a cut session was answered with the refusal")
	}
}

// Without an owner's refusal, a request after the drain gets a bare 503.
func TestARefusalWithoutAnOwnerAnswerIsA503(t *testing.T) {
	q := New(nil, nil)
	q.Drain(0)
	rec := httptest.NewRecorder()
	q.Serve(rec, httptest.NewRequest(http.MethodGet, "/", nil), http.NotFoundHandler())
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
}
