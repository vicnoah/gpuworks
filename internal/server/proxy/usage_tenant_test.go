package proxy

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/rollup"
	"gpuworks.ai/gpuworks/internal/server/uxrecord"
)

// Run with the tag the tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run 'TestGatewayUsageIsTheRequestsTenant' ./internal/server/proxy/

// A request's usage is its tenant's (ADR 0099 decision 4): the key's on
// /v1. Two tenants' requests for the same served name, rolled up and
// written as the live path does, are rows of their own tenants.
func TestGatewayUsageIsTheRequestsTenant(t *testing.T) {
	rig := newTenantRoutingRig(t)
	var mu sync.Mutex
	var records []uxrecord.Request
	rig.p.SetRequestSink(func(r uxrecord.Request) { mu.Lock(); records = append(records, r); mu.Unlock() })
	for _, key := range []string{rig.mineKey, rig.theirKey} {
		if code, body := rig.chat(t, key, "alpha"); code != http.StatusOK {
			t.Fatalf("chat = %d %s", code, body)
		}
	}
	if code, body := rig.chat(t, rig.theirKey, "gamma"); code != http.StatusOK {
		t.Fatalf("chat = %d %s", code, body)
	}
	mu.Lock()
	acc := rollup.NewRequests()
	for _, r := range records {
		acc.Observe(r)
	}
	mu.Unlock()
	if err := rig.st.AddUsage(context.Background(), acc.TakeUsage()); err != nil {
		t.Fatal(err)
	}
	var rows []string
	if err := rig.st.DB().Raw(`SELECT tenant_id || '|' || deployment_id || '|' || source || '|' || requests FROM usage_hourly ORDER BY tenant_id, deployment_id`).Scan(&rows).Error; err != nil {
		t.Fatal(err)
	}
	want := []string{
		fmt.Sprintf("1|%d|%d|1", rig.alpha, uxrecord.SourceAPI),
		fmt.Sprintf("2|%d|%d|1", rig.theirAlpha, uxrecord.SourceAPI),
		fmt.Sprintf("2|%d|%d|1", rig.gamma, uxrecord.SourceAPI),
	}
	if fmt.Sprint(rows) != fmt.Sprint(want) {
		t.Fatalf("usage rows = %v, want %v", rows, want)
	}
}
