package enrollment

import (
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// A member asks another for its storage stall warning on the fixed path,
// with its member certificate and an empty JSON body, and reads the literal
// answer. A member that gives no warning answers without the key; one whose
// program predates the question answers 404, which reads as unknown and not
// as no warning.
func TestClusterStorageStallsReadsTheLiteralAnswer(t *testing.T) {
	if ClusterStorageStallsPath != "/_cluster/storage-stalls" {
		t.Fatalf("path %q", ClusterStorageStallsPath)
	}
	const warning = `{"storage_stalls":{"code":"CLUSTER_STALLS_EXCEED_TIER","tier":"slow-storage","recorded_tier":"slow-storage","election_timeout_ms":750,"threshold_ms":600,"log_write_max_ms":2252,"loop_late_max_ms":1580,"over_minutes":12,"window_minutes":15,"suggested_tier":"slow-storage@190ms","steps":["slow-storage@160ms","slow-storage@190ms"],"since":"2026-12-05T01:34:33Z"}}`
	answer := warning
	status := http.StatusOK
	f, provider := quorumFactsClientEndpoint(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != ClusterStorageStallsPath || string(body) != "{}" ||
			r.Header.Get("Content-Type") != "application/json" || r.TLS == nil || len(r.TLS.PeerCertificates) != 1 {
			t.Errorf("request %s %s %q", r.Method, r.URL.Path, body)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	cert, key := catalogMember(t, f)
	client := f.client(t)

	got, err := client.ClusterStorageStalls(t.Context(), cert, key, provider)
	want := &ClusterStorageStalls{
		Code: "CLUSTER_STALLS_EXCEED_TIER", Tier: "slow-storage", RecordedTier: "slow-storage",
		ElectionTimeoutMS: 750, ThresholdMS: 600, LogWriteMaxMS: 2252, LoopLateMaxMS: 1580,
		OverMinutes: 12, WindowMinutes: 15, SuggestedTier: "slow-storage@190ms",
		Steps: []string{"slow-storage@160ms", "slow-storage@190ms"},
		Since: time.Date(2026, 12, 5, 1, 34, 33, 0, time.UTC),
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("warning = %+v, %v", got, err)
	}

	// The third code names no tier and carries the limit instead.
	answer = `{"storage_stalls":{"code":"CLUSTER_STALLS_TOO_LONG_FOR_ANY_TIER","tier":"slow-storage","election_timeout_ms":750,"threshold_ms":600,"log_write_max_ms":2543,"loop_late_max_ms":1853,"over_minutes":15,"window_minutes":15,"limit_ms":2400,"since":"2026-12-05T01:34:33Z"}}`
	if got, err := client.ClusterStorageStalls(t.Context(), cert, key, provider); err != nil || got == nil || got.LimitMS != 2400 || got.SuggestedTier != "" || got.Steps != nil {
		t.Fatalf("too long = %+v, %v", got, err)
	}

	answer = `{}`
	if got, err := client.ClusterStorageStalls(t.Context(), cert, key, provider); err != nil || got != nil {
		t.Fatalf("no warning = %+v, %v", got, err)
	}

	status, answer = http.StatusNotFound, "404 page not found\n"
	if got, err := client.ClusterStorageStalls(t.Context(), cert, key, provider); !errors.Is(err, ErrStorageStallsQuestionUnknown) || got != nil {
		t.Fatalf("old member = %+v, %v", got, err)
	}

	status = http.StatusForbidden
	if _, err := client.ClusterStorageStalls(t.Context(), cert, key, provider); err == nil || errors.Is(err, ErrStorageStallsQuestionUnknown) {
		t.Fatalf("refused = %v, want an error that is not unknown", err)
	}

	status = http.StatusOK
	for _, bad := range []string{`not json`, `{"storage_stalls":{}}`} {
		answer = bad
		if got, err := client.ClusterStorageStalls(t.Context(), cert, key, provider); err == nil || got != nil {
			t.Fatalf("answer %q = %+v, %v", bad, got, err)
		}
	}

	// The endpoint must present the expected member key.
	answer = warning
	if _, err := client.ClusterStorageStalls(t.Context(), cert, key, strings.Repeat("e", 64)); err == nil {
		t.Fatal("an endpoint with another member key was accepted")
	}
}
