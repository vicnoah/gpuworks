package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/benchqueue"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// The meta carries what the wizard says about the queue: the site's longest
// wait as it is set, the queued status, and the conflict kinds the server's
// queue rule decides with, each with its text in every language.
func TestBenchmarkMetaCarriesTheQueue(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "benchmark_queue_meta"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	signer, _ := auth.NewTokenSigner("benchmark-queue-meta", time.Hour)
	token, _ := managementSessionTestToken(t, st, signer, auth.Claims{UserID: 1, Username: "admin", Role: "admin"})
	h := Router(Deps{Store: st, Bus: bus.New(), AuthSigner: signer})
	read := func() (int, map[string]json.RawMessage) {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/benchmarks/meta", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var body map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("status %d body %s: %v", w.Code, w.Body.String(), err)
		}
		return w.Code, body
	}
	code, body := read()
	if code != http.StatusOK || string(body["queue_max_wait_s"]) != "86400" {
		t.Fatalf("default: status %d queue_max_wait_s %s", code, body["queue_max_wait_s"])
	}
	if _, ok := body["modes"]; !ok {
		t.Fatal("the dictionary's own fields are no longer at the top level")
	}
	if err := st.SetBenchmarkQueuePolicy(store.BenchmarkQueuePolicy{MaxWaitSeconds: 3600}); err != nil {
		t.Fatal(err)
	}
	if _, body = read(); string(body["queue_max_wait_s"]) != "3600" {
		t.Fatalf("after setting 3600: queue_max_wait_s %s", body["queue_max_wait_s"])
	}

	var kinds []struct {
		Value       string            `json:"value"`
		Label       map[string]string `json:"label"`
		Description map[string]string `json:"description"`
	}
	if err := json.Unmarshal(body["conflict_kinds"], &kinds); err != nil {
		t.Fatal(err)
	}
	values := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		values = append(values, kind.Value)
		if kind.Label["en"] == "" || kind.Label["zh"] == "" || kind.Description["en"] == "" || kind.Description["zh"] == "" {
			t.Errorf("conflict kind %q lacks text: %+v", kind.Value, kind)
		}
	}
	if !slices.Equal(values, benchqueue.Kinds) {
		t.Fatalf("conflict kinds %v, want the queue rule's %v in its order", values, benchqueue.Kinds)
	}
	var statuses []struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(body["statuses"], &statuses); err != nil || len(statuses) == 0 || statuses[0].Value != "queued" {
		t.Fatalf("statuses %s: want queued first", body["statuses"])
	}
}
