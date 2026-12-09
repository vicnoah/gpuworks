//go:build linux && dqlite && hamatrix

package cli

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// otlpReceiver is an OTLP/HTTP JSON receiver in the test process, as an
// OpenTelemetry Collector answers one: POST /v1/traces with a JSON
// ExportTraceServiceRequest, gzip when Content-Encoding says so, answered
// with an ExportTraceServiceResponse. Anything else is refused with 400, as
// the exporter's final, non-retryable answer (the collector itself answers
// 404, 405 or 415 by case, which the exporter treats the same way;
// test/l2/trace_export_process_test.go holds the same shape against the
// shipped binary).
type otlpReceiver struct {
	server *httptest.Server
	mu     sync.Mutex
	traces map[string]int
}

func newOTLPReceiver(t *testing.T) *otlpReceiver {
	t.Helper()
	r := &otlpReceiver{traces: map[string]int{}}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/traces" || req.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "not an OTLP/HTTP JSON export", http.StatusBadRequest)
			return
		}
		body := io.Reader(req.Body)
		if req.Header.Get("Content-Encoding") == "gzip" {
			zr, err := gzip.NewReader(req.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			body = zr
		}
		var export struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []struct {
						TraceID string `json:"traceId"`
					} `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		if err := json.NewDecoder(body).Decode(&export); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.mu.Lock()
		for _, rs := range export.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				for _, s := range ss.Spans {
					r.traces[s.TraceID]++
				}
			}
		}
		r.mu.Unlock()
		_, _ = io.WriteString(w, `{"partialSuccess":{}}`)
	}))
	t.Cleanup(r.server.Close)
	return r
}

func (r *otlpReceiver) received(trace string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.traces[trace] > 0
}

// newTraceID is a random W3C trace id, lower-case hex.
func newTraceID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// apiKey creates a gateway API key.
func (c *handoverCluster) apiKey(t *testing.T, name string) string {
	t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	c.api(t, http.MethodPost, "/api/v1/apikeys", map[string]any{"name": name}, http.StatusCreated, &created)
	if created.Key == "" {
		t.Fatalf("API key %s came back without its key", name)
	}
	return created.Key
}

// chatOn sends one chat request for served through member m's gateway with
// key, continuing the caller's sampled trace trace.
func chatOn(m *clusterServeMember, key, served, trace string) error {
	body, _ := json.Marshal(map[string]any{"model": served, "max_tokens": 2, "messages": []map[string]string{{"role": "user", "content": "hi"}}})
	req, err := http.NewRequest(http.MethodPost, "http://"+m.http+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Traceparent", "00-"+trace+"-"+trace[:16]+"-01")
	sent := time.Now()
	resp, err := handoverHTTP.Do(req)
	if err != nil {
		return err
	}
	data, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		refusal, retryAfter := resp.Header.Get(proto.RefusalHeader), resp.Header.Get("Retry-After")
		return &handoverStatusError{method: http.MethodPost, path: "/v1/chat/completions (" + served + ")", member: m.name, code: resp.StatusCode, body: bytes.TrimSpace(data),
			refused: refusal != "" || retryAfter != "", refusal: refusal, retryAfter: retryAfter, took: time.Since(sent)}
	}
	return nil
}

// telemetryRow is O5. The trace export is set once, through the API, to a
// receiver in the test process. After each leader change a chat that
// continues a caller's trace is sent through every live member; a member
// forwards business to the leader (member_forward.go), so each must reach
// the leader that now serves, and the span the leader's exporter sends must
// reach the receiver, found by the trace id. A leader that started again
// reads the setting back from the replicated store. Followers' own
// exporters serve no request and are not observed.
//
// The usage report, the row's other half, runs in the leader's term
// (businessWorkerPlan's usage_report), which moves with every other
// leader-only worker (TestALeaderChangeMovesEveryLeaderOnlyWorker and this
// test's one-term check). Its delivery is not driven: the endpoints are
// constants of the binary (usagereport.DefaultEndpoints), and it is sent once
// a day besides a first start or being switched back on.
func (c *handoverCluster) telemetryRow(t *testing.T, served string) probe {
	t.Helper()
	receiver := newOTLPReceiver(t)
	key := c.apiKey(t, "handover-o5")
	c.api(t, http.MethodPut, "/api/v1/telemetry/export", map[string]any{"enabled": true, "endpoint": receiver.server.URL, "sample_ratio": 1}, http.StatusOK, nil)
	return probe{row: "O5", check: func(t *testing.T, since time.Time) error {
		var problems []string
		for _, m := range c.live() {
			trace := newTraceID()
			var err error
			// Only a refusal that names why and when to ask again, or no
			// answer at all, is sent again; any other answer is the cell's,
			// a member that came back from the event and answers 404 or 503
			// for the watched model (its routes not yet rebuilt) among them.
			for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
				if err = chatOn(m, key, served, trace); err == nil || !resendable(err) || time.Now().After(deadline) {
					break
				}
			}
			if err != nil {
				problems = append(problems, err.Error())
				continue
			}
			deadline := time.Now().Add(time.Minute)
			for !receiver.received(trace) && time.Now().Before(deadline) {
				time.Sleep(500 * time.Millisecond)
			}
			if !receiver.received(trace) {
				var status struct {
					Status json.RawMessage `json:"status"`
				}
				_ = c.tryOn(m, http.MethodGet, "/api/v1/telemetry/export", nil, http.StatusOK, &status)
				problems = append(problems, fmt.Sprintf("a chat through %s (trace %s) answered and no span of it was exported within a minute (export status through %s: %s)", m.name, trace, m.name, status.Status))
			}
		}
		if len(problems) > 0 {
			return fmt.Errorf("%s", strings.Join(problems, "; "))
		}
		return nil
	}}
}
