package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
)

// fault is an answer forced on the next matching requests, set through
// /_fake/faults: an error status in the site's shape (a 429 or 503 a hub
// throttles or fails with), or, with truncate_after, the real answer cut off
// after that many body bytes with the connection dropped.
type fault struct {
	Path          string `json:"path,omitempty"` // prefix; empty: any
	Status        int    `json:"status,omitempty"`
	RetryAfter    string `json:"retry_after,omitempty"`
	TruncateAfter int64  `json:"truncate_after,omitempty"`
	Count         int    `json:"count"`
}

type faultQueue struct {
	mu     sync.Mutex
	faults []fault
}

// take removes one use of the first fault matching path.
func (q *faultQueue) take(path string) (fault, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.faults {
		if !strings.HasPrefix(path, q.faults[i].Path) {
			continue
		}
		f := q.faults[i]
		if q.faults[i].Count--; q.faults[i].Count <= 0 {
			q.faults = append(q.faults[:i], q.faults[i+1:]...)
		}
		return f, true
	}
	return fault{}, false
}

// control is the fake's own endpoint, outside both sites' paths: POST
// queues a fault, DELETE clears them.
func (q *faultQueue) control(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/_fake/faults" {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodPost:
		var f fault
		err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&f)
		statusFault := f.Status >= 400 && f.Status <= 599 && f.TruncateAfter == 0
		cutFault := f.Status == 0 && f.TruncateAfter > 0
		if err != nil || f.Count < 1 || !(statusFault || cutFault) {
			http.Error(w, `want {"count":>=1,"path"?} with either "status":400-599 ("retry_after"?) or "truncate_after":>0`, http.StatusBadRequest)
			return
		}
		q.mu.Lock()
		q.faults = append(q.faults, f)
		q.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case http.MethodDelete:
		q.mu.Lock()
		q.faults = nil
		q.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// answerFault answers a status fault the way the site the path belongs to
// answers errors.
func answerFault(w http.ResponseWriter, path string, f fault) {
	if f.RetryAfter != "" {
		w.Header().Set("Retry-After", f.RetryAfter)
	}
	message := http.StatusText(f.Status)
	if f.Status == http.StatusTooManyRequests {
		message = "You have exceeded our rate limit. Please try again later."
	}
	if strings.HasPrefix(path, "/api/v1/models/") || strings.HasPrefix(path, "/models/") {
		msError(w, f.Status, f.Status, message)
		return
	}
	hfError(w, f.Status, "", message)
}

// cutWriter passes through limit body bytes, then drops the connection the
// way a reset mid-download does.
type cutWriter struct {
	http.ResponseWriter
	limit int64
}

func (c *cutWriter) Write(p []byte) (int, error) {
	if int64(len(p)) <= c.limit {
		c.limit -= int64(len(p))
		return c.ResponseWriter.Write(p)
	}
	_, _ = c.ResponseWriter.Write(p[:c.limit])
	c.limit = 0
	c.Flush()
	panic(http.ErrAbortHandler)
}

func (c *cutWriter) Flush() {
	if flusher, ok := c.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}
