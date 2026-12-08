//go:build linux && dqlite

package app

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A member's authenticated GET /api/v1/healthz carries the member's own
// answers whatever the client accepts. A browser or a Go client asks for gzip
// by default; the management API compresses its JSON for them, and the
// answer it compresses is the member's answer, not the plain server health.
//
//	GPUWORKS_DQLITE_BIN=<gpuworks-dqlite> GPUWORKS_TEST_STRICT=1 CGO_ENABLED=0 \
//	  go test -tags=dqlite,nosqlite3 ./internal/server/app -count=1 -run '^TestMemberHealthKeepsTheMemberAnswersUnderGzip$'
func TestMemberHealthKeepsTheMemberAnswersUnderGzip(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "member.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	st.SetLocalSchedulingLeader(func(context.Context) (bool, error) { return false, nil })
	signer, token := memberAdminSession(t, st, "member-health-gzip")
	refusals, _ := newTestRefusals(1)
	refusals.record(refusalNoKnownLeader)
	_, entry := memberHealthEntry(t, st, signer, refusals)
	server := httptest.NewServer(entry)
	t.Cleanup(server.Close)

	get := func(t *testing.T, encoding string) (*http.Response, map[string]any) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/v1/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		// Set explicitly so the transport neither adds nor undoes gzip.
		req.Header.Set("Accept-Encoding", encoding)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body io.Reader = resp.Body
		if encoding == "gzip" {
			if got := resp.Header.Get("Content-Encoding"); got != "gzip" {
				t.Fatalf("Content-Encoding %q, want gzip", got)
			}
			zr, err := gzip.NewReader(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			defer zr.Close()
			body = zr
		}
		raw, err := io.ReadAll(body)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("body %q: %v", raw, err)
		}
		return resp, payload
	}

	_, plain := get(t, "identity")
	for _, encoding := range []string{"identity", "gzip"} {
		t.Run(encoding, func(t *testing.T) {
			resp, payload := get(t, encoding)
			if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("%d Content-Type %q Cache-Control %q", resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"))
			}
			if payload["status"] != "ok" || payload["live"] != true || payload["business_ready"] != true || payload["schedulable"] != false || payload["entry_candidate"] != true {
				t.Fatalf("member answers missing or wrong: %v", payload)
			}
			if refused, _ := payload["business_refusals"].(map[string]any); len(refused) != 1 || refused[refusalNoKnownLeader] != float64(1) {
				t.Fatalf("business_refusals = %v", payload["business_refusals"])
			}
			for key, want := range plain {
				if key != "sessions" && payload[key] == nil {
					t.Fatalf("%s missing; plain answer has %v", key, want)
				}
			}
		})
	}
}
