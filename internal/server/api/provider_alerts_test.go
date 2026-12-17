package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/provider"
	"gpuworks.ai/gpuworks/internal/server/store"
)

func TestProviderListAggregatesClusterConflictsStalledAndReadErrors(t *testing.T) {
	box, err := auth.NewSecretbox("provider-alerts-test-secret")
	if err != nil {
		t.Fatal(err)
	}
	drv := &apiClusterDriver{}
	var svc *provider.Service
	rig := newTokenRig(t, func(d *Deps) {
		svc = provider.NewService(d.Store, box)
		svc.SetDriver(drv)
		d.Providers = svc
	})

	p, err := svc.Add(context.Background(), drv.Name(), "aliyun-prod", provider.Credentials{APIKey: "ak"})
	if err != nil {
		t.Fatal(err)
	}
	pid := p.ID
	cluster, err := rig.st.CreateKubeCluster(store.KubeCluster{
		Name: "ack-gpu", Namespace: "gpuworks-system", ServerURL: "https://gw.example:8800",
		AgentImage: "reg.example/gpuworks-agent:v1", StateDir: "/opt/gpuworks",
		EnginePorts: "40000-42767", IdleReturnSeconds: 60, Priority: 10000,
		ProviderID: &pid, ProviderClusterID: "c-gpu",
	})
	if err != nil {
		t.Fatal(err)
	}
	stalledAt := time.Now().UTC().Add(-(provider.EnrollmentStalledAfter + time.Minute))
	if err := rig.st.DB().Model(&store.KubeCluster{}).Where("id = ?", cluster.ID).Update("created_at", stalledAt).Error; err != nil {
		t.Fatal(err)
	}

	// Report one node conflict on the managed ACK cluster.
	rec := rig.do("", http.MethodPost, "/api/v1/kube/conflict", fmt.Sprintf(`{"token":%q,"node_name":"ack-node-1","reason":%q}`, cluster.Token, dto.KubeConflictHostAgentConf))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("report conflict = %d %s", rec.Code, rec.Body)
	}

	// Simulate an ACK RAM permission failure when listing the account's clusters.
	drv.listErr = messages.WrapProductError(messages.ErrorAliyunPermissionDenied, "denied", nil, errors.New("Forbidden.RAM"))
	if rec := rig.do(rig.session, http.MethodGet, fmt.Sprintf("/api/v1/providers/%d/clusters", p.ID), ""); rec.Code != 424 {
		t.Fatalf("clusters permission failure = %d %s, want 424", rec.Code, rec.Body)
	}

	readAlerts := func() (string, []struct {
		Code     string `json:"code"`
		Severity string `json:"severity"`
		Count    int    `json:"count"`
	}) {
		t.Helper()
		rec := rig.do(rig.session, http.MethodGet, "/api/v1/providers", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("list providers = %d %s", rec.Code, rec.Body)
		}
		var out struct {
			Items []struct {
				State  string `json:"state"`
				Alerts []struct {
					Code     string `json:"code"`
					Severity string `json:"severity"`
					Count    int    `json:"count"`
				} `json:"alerts"`
			} `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Items) != 1 {
			t.Fatalf("providers = %d, want 1", len(out.Items))
		}
		return out.Items[0].State, out.Items[0].Alerts
	}

	state, alerts := readAlerts()
	if state != provider.AccountValid {
		t.Fatalf("state = %q, want valid", state)
	}
	want := map[string]int{"node_conflict": 1, "cluster_stalled": 1, "permission_missing": 0}
	if len(alerts) != len(want) {
		t.Fatalf("alerts = %+v, want %v", alerts, want)
	}
	for _, a := range alerts {
		if count, ok := want[a.Code]; !ok || a.Count != count {
			t.Fatalf("unexpected alert %+v (want %v)", a, want)
		}
	}

	// Simulate a non-permission read failure (e.g. expired AK/SK before Sync runs).
	drv.listErr = messages.WrapProductError(messages.ErrorAliyunAccessKeyInvalid, "invalid key", nil, errors.New("InvalidAccessKeyId.NotFound"))
	if rec := rig.do(rig.session, http.MethodGet, fmt.Sprintf("/api/v1/providers/%d/clusters", p.ID), ""); rec.Code != 424 {
		t.Fatalf("clusters auth failure = %d %s, want 424", rec.Code, rec.Body)
	}
	_, alerts = readAlerts()
	foundReadFailed := false
	for _, a := range alerts {
		if a.Code == "cluster_read_failed" {
			foundReadFailed = true
		}
	}
	if !foundReadFailed {
		t.Fatalf("expected cluster_read_failed alert, got %+v", alerts)
	}

	// Once cluster listing succeeds and the node enrolls, all alerts clear.
	drv.listErr = nil
	if rec := rig.do(rig.session, http.MethodGet, fmt.Sprintf("/api/v1/providers/%d/clusters", p.ID), ""); rec.Code != http.StatusOK {
		t.Fatalf("clusters recovery = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.do("", http.MethodPost, "/api/v1/kube/enroll", fmt.Sprintf(`{"token":%q,"cluster_uid":"uid-ack-1","node_name":"ack-node-1"}`, cluster.Token)); rec.Code != http.StatusOK {
		t.Fatalf("enroll recovery = %d %s", rec.Code, rec.Body)
	}
	_, alerts = readAlerts()
	if len(alerts) != 0 {
		t.Fatalf("expected all alerts cleared after recovery, got %+v", alerts)
	}
}
