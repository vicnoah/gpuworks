package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

func TestWriteSSELogLineUsesPlainTextPayload(t *testing.T) {
	var got bytes.Buffer
	if err := writeSSELogLine(&got, "INFO <ok>\x1b[32mready\x1b[0m"); err != nil {
		t.Fatal(err)
	}
	want := "data: INFO <ok>\x1b[32mready\x1b[0m\n\n"
	if got.String() != want {
		t.Fatalf("SSE payload = %q, want %q", got.String(), want)
	}
}

func TestWriteSSELogLinePrefixesEmbeddedLines(t *testing.T) {
	var got bytes.Buffer
	if err := writeSSELogLine(&got, "first\nsecond\r"); err != nil {
		t.Fatal(err)
	}
	if want := "data: first\ndata: second\n\n"; got.String() != want {
		t.Fatalf("SSE payload = %q, want %q", got.String(), want)
	}
}

// logtailStreams is the hub as the live log handler sees it: OpenLogtail
// fails the way the hub does when the node's agent is not connected, or
// hands back the agent's stream (a net.Pipe that ends at EOF).
type logtailStreams struct {
	fakeNodeStreams
	open func(nodeUUID, ref string) (net.Conn, error)
}

func (s *logtailStreams) OpenLogtail(_ context.Context, nodeUUID, ref string) (net.Conn, error) {
	return s.open(nodeUUID, ref)
}

func newLogtailHandlers(t *testing.T, open func(nodeUUID, ref string) (net.Conn, error)) (*apiHandlers, *store.Node) {
	t.Helper()
	st, err := store.Open(memdb.DSN(t, "api_instance_logs"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	node, err := st.RegisterNode("gpu1", store.HashToken("a"), "gpu1")
	if err != nil {
		t.Fatal(err)
	}
	deployment, err := createDeployment(st, &store.Deployment{Name: "logs", ServedName: "logs-served", State: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "inst-logs", DeploymentID: deployment.ID, NodeID: node.ID, State: proto.InstRunning, APIPort: 31000}); err != nil {
		t.Fatal(err)
	}
	return &apiHandlers{d: Deps{Store: st, NodeStreams: &logtailStreams{open: open}}}, node
}

func serveInstanceLogs(h *apiHandlers, uuid string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/instances/"+uuid+"/logs", nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("uuid", uuid)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, route))
	rec := httptest.NewRecorder()
	h.instanceLogs(rec, req)
	return rec
}

// While the node's agent is away the stream cannot open; the answer says when
// to ask again, so the console retries instead of giving up (GWKS-769).
func TestInstanceLogsAgentAwayAnswersRetryAfter(t *testing.T) {
	var opened []string
	h, node := newLogtailHandlers(t, func(nodeUUID, ref string) (net.Conn, error) {
		opened = append(opened, nodeUUID+"/"+ref)
		return nil, errors.New("node not connected: " + nodeUUID)
	})
	rec := serveInstanceLogs(h, "inst-logs")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After = %q, want 2", got)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q is not JSON: %v", rec.Body, err)
	}
	if body["code"] != "SERVICE_UNAVAILABLE" || body["error"] != "node not connected: "+node.UUID {
		t.Fatalf("body = %v", body)
	}
	if want := []string{node.UUID + "/inst-logs"}; len(opened) != 1 || opened[0] != want[0] {
		t.Fatalf("opened %v, want %v", opened, want)
	}
}

// An unknown instance is not a state that passes: no Retry-After, and the
// agent is never asked.
func TestInstanceLogsUnknownInstanceGivesNoRetryAfter(t *testing.T) {
	h, _ := newLogtailHandlers(t, func(string, string) (net.Conn, error) {
		t.Fatal("an unknown instance must not open a stream")
		return nil, nil
	})
	rec := serveInstanceLogs(h, "no-such-instance")
	if rec.Code != http.StatusNotFound || rec.Header().Get("Retry-After") != "" {
		t.Fatalf("status = %d, Retry-After = %q; want 404 without Retry-After", rec.Code, rec.Header().Get("Retry-After"))
	}
}

// A stream that opens answers text/event-stream with each agent line as one
// event, and no Retry-After.
func TestInstanceLogsStreamsTheAgentLines(t *testing.T) {
	h, _ := newLogtailHandlers(t, func(string, string) (net.Conn, error) {
		server, client := net.Pipe()
		go func() {
			_, _ = server.Write([]byte("first\nsecond\n"))
			_ = server.Close()
		}()
		return client, nil
	})
	rec := serveInstanceLogs(h, "inst-logs")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/event-stream" || rec.Header().Get("Retry-After") != "" {
		t.Fatalf("status = %d, headers %v", rec.Code, rec.Header())
	}
	if got, want := rec.Body.String(), "data: first\n\ndata: second\n\n"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}
