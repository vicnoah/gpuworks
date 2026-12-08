//go:build linux && dqlite

package app

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster"
	"gpuworks.ai/gpuworks/internal/server/cluster/identity"
	"gpuworks.ai/gpuworks/internal/server/cluster/storagetier"
	"gpuworks.ai/gpuworks/internal/server/enrollment"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

func stallsCall(t *testing.T, handler http.Handler, peer *x509.Certificate) (int, string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, enrollment.ClusterStorageStallsPath, strings.NewReader(`{}`))
	if peer != nil {
		request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{peer}}
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Code, recorder.Body.String()
}

// An admitted member asking the storage stall question gets this member's
// warning under exactly these keys, with the tier its installation records
// read when the warning stands; no warning leaves the key out; a caller
// without an admitted key gets nothing.
func TestClusterStorageStallsQuestionAnswersAdmittedMembers(t *testing.T) {
	fixture := newClosedFactsTLSFixture(t)
	fixture.bundle.dataDir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(fixture.bundle.dataDir, "cluster-enrollment"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.bundle.dataDir, "cluster-enrollment", "config.json"), []byte(`{"storage_tier":"slow-storage"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The transport policy admits this member's key and the asker's, not
	// the other key the cluster's authority signed.
	local := Config{DataDir: fixture.bundle.dataDir, DBPath: filepath.Join(fixture.bundle.dataDir, "gpuworks.db")}
	allowed := []string{fixture.serverKey, fixture.requesterKey}
	sort.Strings(allowed)
	path, _, err := ClusterTransportPolicyPath(local)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := identity.PublishTransportPolicy(path, 0, identity.TransportPolicy{ClusterID: fixture.bundle.info.ClusterID,
		CAFingerprint: fixture.bundle.info.CAFingerprint, Revision: 1, AllowedKeys: allowed}); err != nil {
		t.Fatal(err)
	}
	handler, err := clusterStorageStallsHandler(fixture.bundle, newMaterialRequestTracker(), local)
	if err != nil {
		t.Fatal(err)
	}
	previous := storageStallsWarning
	t.Cleanup(func() { storageStallsWarning = previous })
	var warning *cluster.StorageStallsWarning
	var readRecorded bool
	storageStallsWarning = func(recorded func() storagetier.Tier) *cluster.StorageStallsWarning {
		if warning == nil {
			return nil
		}
		readRecorded = true
		w := *warning
		w.RecordedTier = recorded()
		return &w
	}

	if code, body := stallsCall(t, handler, fixture.requesterPair.Leaf); code != http.StatusOK || body != "{}\n" || readRecorded {
		t.Fatalf("no warning = %d %q (recorded tier read: %v)", code, body, readRecorded)
	}

	suggested, _ := storagetier.SlowStorage.WithLatency(190 * time.Millisecond)
	first, _ := storagetier.SlowStorage.WithLatency(160 * time.Millisecond)
	warning = &cluster.StorageStallsWarning{
		Code: messages.ErrorClusterStallsExceedTier,
		StorageStallsReport: cluster.StorageStallsReport{Firing: true, Since: time.Date(2026, 12, 5, 9, 34, 33, 0, time.FixedZone("CST", 8*3600)),
			OverMinutes: 12, WindowMinutes: 15, ElectionTimeout: 750 * time.Millisecond, LogWriteMax: 2252 * time.Millisecond, LoopLateMax: 1580 * time.Millisecond},
		Tier: storagetier.SlowStorage, Threshold: 600 * time.Millisecond, SuggestedTier: suggested, Steps: []storagetier.Tier{first, suggested},
	}
	want := `{"storage_stalls":{"code":"CLUSTER_STALLS_EXCEED_TIER","tier":"slow-storage","recorded_tier":"slow-storage","election_timeout_ms":750,"threshold_ms":600,"log_write_max_ms":2252,"loop_late_max_ms":1580,"over_minutes":12,"window_minutes":15,"suggested_tier":"slow-storage@190ms","steps":["slow-storage@160ms","slow-storage@190ms"],"since":"2026-12-05T01:34:33Z"}}` + "\n"
	if code, body := stallsCall(t, handler, fixture.requesterPair.Leaf); code != http.StatusOK || body != want {
		t.Fatalf("warning = %d\n got %s\nwant %s", code, body, want)
	}

	// The third code names no tier and carries the limit.
	warning = &cluster.StorageStallsWarning{
		Code: messages.ErrorClusterStallsTooLongForAnyTier,
		StorageStallsReport: cluster.StorageStallsReport{Firing: true, Since: time.Date(2026, 12, 5, 1, 34, 33, 0, time.UTC),
			OverMinutes: 15, WindowMinutes: 15, ElectionTimeout: 750 * time.Millisecond, LogWriteMax: 2543 * time.Millisecond, LoopLateMax: 1853 * time.Millisecond},
		Tier: storagetier.SlowStorage, Threshold: 600 * time.Millisecond, Limit: 2400 * time.Millisecond,
	}
	want = `{"storage_stalls":{"code":"CLUSTER_STALLS_TOO_LONG_FOR_ANY_TIER","tier":"slow-storage","recorded_tier":"slow-storage","election_timeout_ms":750,"threshold_ms":600,"log_write_max_ms":2543,"loop_late_max_ms":1853,"over_minutes":15,"window_minutes":15,"limit_ms":2400,"since":"2026-12-05T01:34:33Z"}}` + "\n"
	if code, body := stallsCall(t, handler, fixture.requesterPair.Leaf); code != http.StatusOK || body != want {
		t.Fatalf("too long = %d\n got %s\nwant %s", code, body, want)
	}

	for name, peer := range map[string]*x509.Certificate{"no certificate": nil, "a key the transport policy does not admit": fixture.otherPair.Leaf} {
		if code, body := stallsCall(t, handler, peer); code != http.StatusForbidden || strings.Contains(body, "storage_stalls") {
			t.Fatalf("%s: %d %q; want 403", name, code, body)
		}
	}
	// The route stays on the listener's own handler while business serves.
	if !listenerObservationPath(enrollment.ClusterStorageStallsPath) {
		t.Fatal("the storage stall question would move to the prepared routes")
	}
}
