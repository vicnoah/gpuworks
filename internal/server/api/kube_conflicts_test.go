package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/provider"
	"gpuworks.ai/gpuworks/internal/server/store"
)

func TestKubeConflictTrackerDedupCapAndTTL(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	tracker := newKubeConflictTracker(func() time.Time { return now })
	tracker.maxPerCluster = 3

	// Repeated pod restarts on the same node must update in place without double-counting.
	tracker.Record(1, "gpu-1", dto.KubeConflictHostAgentConf, "")
	now = now.Add(time.Minute)
	tracker.Record(1, "gpu-1", dto.KubeConflictStateDirLocked, "")
	got := tracker.List(1)
	if len(got) != 1 || got[0].NodeName != "gpu-1" || got[0].Reason != dto.KubeConflictStateDirLocked || !got[0].ReportedAt.Equal(now) {
		t.Fatalf("after restart dedup: got %+v", got)
	}

	// Per-cluster cap evicts the oldest entry when exceeded.
	now = now.Add(time.Minute)
	tracker.Record(1, "gpu-2", dto.KubeConflictHostAgentConf, "")
	now = now.Add(time.Minute)
	tracker.Record(1, "gpu-3", dto.KubeConflictHostAgentConf, "")
	now = now.Add(time.Minute)
	tracker.Record(1, "gpu-4", dto.KubeConflictHostAgentConf, "")
	got = tracker.List(1)
	if len(got) != 3 {
		t.Fatalf("cap = %d, want 3: %+v", len(got), got)
	}
	for _, c := range got {
		if c.NodeName == "gpu-1" {
			t.Fatalf("oldest entry gpu-1 should have been evicted: %+v", got)
		}
	}

	// TTL expires entries once pods stop reporting after remediation.
	now = now.Add(kubeConflictTTL + time.Second)
	if got := tracker.List(1); len(got) != 0 {
		t.Fatalf("after TTL expiry: got %+v, want empty", got)
	}
	if counts := tracker.NodeNamesByCluster(); len(counts) != 0 {
		t.Fatalf("counts after TTL expiry = %v, want empty", counts)
	}
}

func TestKubeConflictEndpointAndClusterDTOOverTheWire(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	rig := newTokenRig(t)
	deps := Deps{AuthSigner: rig.signer, Store: rig.st, SchedulingActivity: replayActivity{rig.st}}
	newRouter := func() http.Handler {
		return routerAt(deps, func() time.Time { return now })
	}
	h := newRouter()
	do := func(handler http.Handler, tok, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Create a cluster and backdate it so enrollment state is stalled.
	c, err := rig.st.CreateKubeCluster(store.KubeCluster{
		Name: "ack-prod", Namespace: "gpuworks-system", ServerURL: "https://gw.example:8800",
		AgentImage: "reg.example/gpuworks-agent:v1", StateDir: "/opt/gpuworks",
		EnginePorts: "40000-42767", IdleReturnSeconds: 60, Priority: 10000,
	})
	if err != nil {
		t.Fatal(err)
	}
	stalledAt := time.Now().UTC().Add(-(provider.EnrollmentStalledAfter + time.Minute))
	if err := rig.st.DB().Model(&store.KubeCluster{}).Where("id = ?", c.ID).Update("created_at", stalledAt).Error; err != nil {
		t.Fatal(err)
	}

	// Reject unknown token, invalid reason, and invalid node name.
	if rec := do(h, "", http.MethodPost, "/api/v1/kube/conflict", `{"token":"bad-tok","node_name":"gpu-1","reason":"host_agent_conf"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("unknown token = %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := do(h, "", http.MethodPost, "/api/v1/kube/conflict", fmt.Sprintf(`{"token":%q,"node_name":"gpu-1","reason":"arbitrary_text"}`, c.Token)); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"FIELD_INVALID"`) || !strings.Contains(rec.Body.String(), `"field":"reason"`) {
		t.Fatalf("invalid reason = %d %s, want 400 FIELD_INVALID for reason", rec.Code, rec.Body)
	}
	if rec := do(h, "", http.MethodPost, "/api/v1/kube/conflict", fmt.Sprintf(`{"token":%q,"node_name":"bad node name!","reason":"host_agent_conf"}`, c.Token)); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"FIELD_INVALID"`) || !strings.Contains(rec.Body.String(), `"field":"node_name"`) {
		t.Fatalf("invalid node_name = %d %s, want 400 FIELD_INVALID for node_name", rec.Code, rec.Body)
	}

	// Valid report creates no node record and surfaces in GET /api/v1/kube/clusters
	// while keeping state == "stalled" with stalled_reason == "node_conflict".
	reportBody := fmt.Sprintf(`{"token":%q,"node_name":"gpu-1","reason":"host_agent_conf"}`, c.Token)
	if rec := do(h, "", http.MethodPost, "/api/v1/kube/conflict", reportBody); rec.Code != http.StatusNoContent {
		t.Fatalf("report conflict = %d %s, want 204", rec.Code, rec.Body)
	}
	// Repeated report from CrashLoopBackOff does not double-count.
	if rec := do(h, "", http.MethodPost, "/api/v1/kube/conflict", reportBody); rec.Code != http.StatusNoContent {
		t.Fatalf("repeat report = %d %s, want 204", rec.Code, rec.Body)
	}

	listCluster := func(handler http.Handler) (dto.KubeCluster, map[string]any) {
		rec := do(handler, rig.session, http.MethodGet, "/api/v1/kube/clusters", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("list clusters = %d %s", rec.Code, rec.Body)
		}
		var out dto.List[dto.KubeCluster]
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		var raw struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		if len(out.Items) != 1 {
			t.Fatalf("clusters = %d, want 1", len(out.Items))
		}
		return out.Items[0], raw.Items[0]
	}

	item, rawItem := listCluster(h)
	if item.State != "stalled" || !item.Stalled {
		t.Fatalf("state=%q stalled=%v, want stalled=true without adding new state enum", item.State, item.Stalled)
	}
	if item.StalledReason != dto.KubeStalledReasonNodeConflict || rawItem["stalled_reason"] != "node_conflict" {
		t.Fatalf("stalled_reason = %q (wire=%v), want node_conflict", item.StalledReason, rawItem["stalled_reason"])
	}
	if item.NodeCount != 0 {
		t.Fatalf("conflict report must not create a node record: node_count=%d", item.NodeCount)
	}
	if len(item.Conflicts) != 1 || item.Conflicts[0].NodeName != "gpu-1" || item.Conflicts[0].Reason != dto.KubeConflictHostAgentConf {
		t.Fatalf("conflicts = %+v", item.Conflicts)
	}

	// Simulate server restart (fresh router/memory): conflicts start empty,
	// and recover immediately when the pod re-reports.
	restarted := newRouter()
	if afterRestart, _ := listCluster(restarted); len(afterRestart.Conflicts) != 0 {
		t.Fatalf("fresh router should start with empty in-memory conflicts: %+v", afterRestart.Conflicts)
	}
	if rec := do(restarted, "", http.MethodPost, "/api/v1/kube/conflict", reportBody); rec.Code != http.StatusNoContent {
		t.Fatalf("re-report after restart = %d", rec.Code)
	}
	if recovered, _ := listCluster(restarted); len(recovered.Conflicts) != 1 {
		t.Fatalf("recovered conflicts = %+v, want 1", recovered.Conflicts)
	}

	// Enrolling gpu-1 clears its conflict immediately and transitions state to active.
	enrollBody := fmt.Sprintf(`{"token":%q,"cluster_uid":"uid-1","node_name":"gpu-1"}`, c.Token)
	if rec := do(restarted, "", http.MethodPost, "/api/v1/kube/enroll", enrollBody); rec.Code != http.StatusOK {
		t.Fatalf("enroll = %d %s", rec.Code, rec.Body)
	}
	active, _ := listCluster(restarted)
	if active.State != "active" || active.Stalled || active.StalledReason != "" || len(active.Conflicts) != 0 {
		t.Fatalf("after enroll: state=%q stalled=%v reason=%q conflicts=%+v", active.State, active.Stalled, active.StalledReason, active.Conflicts)
	}

	// Enrolling from another cluster UID records other_cluster conflict.
	otherBody := fmt.Sprintf(`{"token":%q,"cluster_uid":"uid-other","node_name":"gpu-9"}`, c.Token)
	if rec := do(restarted, "", http.MethodPost, "/api/v1/kube/enroll", otherBody); rec.Code != http.StatusForbidden {
		t.Fatalf("other_cluster = %d %s, want 403", rec.Code, rec.Body)
	}
	withOther, _ := listCluster(restarted)
	if len(withOther.Conflicts) != 1 || withOther.Conflicts[0].NodeName != "gpu-9" || withOther.Conflicts[0].Reason != dto.KubeConflictOtherCluster {
		t.Fatalf("other_cluster conflict = %+v", withOther.Conflicts)
	}

	// Cleanup via TTL removes resolved conflicts even if node never enrolls.
	now = now.Add(kubeConflictTTL + time.Second)
	if expired, _ := listCluster(restarted); len(expired.Conflicts) != 0 {
		t.Fatalf("expired conflicts = %+v, want empty", expired.Conflicts)
	}
}
