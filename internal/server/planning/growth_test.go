package planning

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// What grows a deployment (ADR 0131 decision 3), judged without a store.
//
//	go test ./internal/server/planning -run '^TestEditGrows$' -count=1 -v
func TestEditGrows(t *testing.T) {
	base := store.Deployment{ID: 1, Engine: "vllm", Replicas: 2, NodeID: 3, NNodes: 1, Placement: `{"tp":2}`}
	with := func(edit func(*store.Deployment)) *store.Deployment {
		d := base
		edit(&d)
		return &d
	}
	same := with(func(*store.Deployment) {})
	for _, tc := range []struct {
		name  string
		next  *store.Deployment
		apply store.DeploymentEditApply
		start bool
		want  bool
	}{
		{"configuration only", with(func(d *store.Deployment) { d.RoutingPolicy = "least_request" }), store.EditApplyNone, false, false},
		{"configuration only, apply unstated", same, "", false, false},
		{"a rolling restart", same, store.EditApplyRolling, false, true},
		{"every instance restarted", same, store.EditApplyAll, false, true},
		{"a start", same, store.EditApplyNone, true, true},
		{"more replicas", with(func(d *store.Deployment) { d.Replicas = 3 }), store.EditApplyNone, false, true},
		{"fewer replicas", with(func(d *store.Deployment) { d.Replicas = 1 }), store.EditApplyNone, false, false},
		{"more cards per replica", with(func(d *store.Deployment) { d.Placement = `{"tp":4}` }), store.EditApplyNone, false, true},
		{"fewer cards per replica", with(func(d *store.Deployment) { d.Placement = `{"tp":1}` }), store.EditApplyNone, false, false},
		{"more cards pinned", with(func(d *store.Deployment) { d.Placement = `{"tp":2,"gpus":[0,1,2]}` }), store.EditApplyNone, false, true},
		{"another node", with(func(d *store.Deployment) { d.NodeID = 4 }), store.EditApplyNone, false, true},
		{"a placement that cannot be read", with(func(d *store.Deployment) { d.Placement = `[` }), store.EditApplyNone, false, true},
	} {
		if got := EditGrows(&base, tc.next, tc.apply, tc.start); got != tc.want {
			t.Errorf("%s: grows = %v, want %v", tc.name, got, tc.want)
		}
	}
	// A multi-node deployment counts its nodes' cards and names its units'
	// nodes: a unit moved to another node grows it.
	multi := store.Deployment{ID: 2, Engine: "vllm", Replicas: 1, NNodes: 2, Placement: `{"tp":4,"units":[{"node_uuid":"a","followers":[{"node_uuid":"b"}]}]}`}
	moved := multi
	moved.Placement = `{"tp":4,"units":[{"node_uuid":"a","followers":[{"node_uuid":"c"}]}]}`
	if !EditGrows(&multi, &moved, store.EditApplyNone, false) {
		t.Error("a unit moved to another node does not grow")
	}
	if EditGrows(&multi, &multi, store.EditApplyNone, false) {
		t.Error("an unchanged multi-node deployment grows")
	}
}

// go test ./internal/server/planning -run '^TestPDUpdateGrows$' -count=1 -v
func TestPDUpdateGrows(t *testing.T) {
	current := &PDPlacement{Mode: "vllm-nixl", Roles: map[string]PDRole{
		"prefill": {TP: 1, Units: []PDUnit{{NodeUUID: "a", GPUIndexes: []int{0}}}},
		"decode":  {TP: 2, Units: []PDUnit{{NodeUUID: "a"}, {NodeUUID: "b"}}},
	}}
	for _, tc := range []struct {
		name  string
		roles map[string]PDRole
		want  bool
	}{
		{"nothing asked", nil, false},
		{"the same units", map[string]PDRole{"decode": {Units: []PDUnit{{NodeUUID: "a"}, {NodeUUID: "b"}}}}, false},
		{"fewer units", map[string]PDRole{"decode": {Units: []PDUnit{{NodeUUID: "a"}}}}, false},
		{"more units", map[string]PDRole{"prefill": {Units: []PDUnit{{NodeUUID: "a"}, {NodeUUID: "b"}}}}, true},
		{"a unit pinning more cards", map[string]PDRole{"prefill": {Units: []PDUnit{{NodeUUID: "a", GPUIndexes: []int{0, 1}}}}}, true},
		// The role's degrees fix a unit's cards: spread over two nodes it
		// takes the same two cards, one on each.
		{"a unit spread over a second node", map[string]PDRole{"decode": {Units: []PDUnit{{NodeUUID: "a", Followers: []PDRank{{NodeUUID: "c"}}}, {NodeUUID: "b"}}}}, false},
		{"a spread unit pinning more cards", map[string]PDRole{"decode": {Units: []PDUnit{{NodeUUID: "a", GPUIndexes: []int{0, 1}, Followers: []PDRank{{NodeUUID: "c", GPUIndexes: []int{0, 1}}}}, {NodeUUID: "b"}}}}, true},
	} {
		if got := PDUpdateGrows(current, tc.roles); got != tc.want {
			t.Errorf("%s: grows = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// go test ./internal/server/planning -run '^TestScheduledReplicasGrow$' -count=1 -v
func TestScheduledReplicasGrow(t *testing.T) {
	plain := &store.Deployment{Replicas: 2}
	pd := &store.Deployment{Placement: `{"pd":{"mode":"vllm-nixl","roles":{"prefill":{"units":[{"node_uuid":"a"}]},"decode":{"units":[{"node_uuid":"a"},{"node_uuid":"b"}]}}}}`}
	for _, tc := range []struct {
		name     string
		dep      *store.Deployment
		role     string
		replicas int
		want     bool
	}{
		{"more replicas", plain, "", 3, true},
		{"the same count", plain, "", 2, false},
		{"fewer replicas", plain, "", 1, false},
		{"a count clamped to the least", plain, "", 0, false},
		{"a PD role grown", pd, "prefill", 2, true},
		{"a PD role kept", pd, "decode", 2, false},
		{"a PD role lowered", pd, "decode", 1, false},
	} {
		if got := ScheduledReplicasGrow(tc.dep, tc.role, tc.replicas); got != tc.want {
			t.Errorf("%s: grows = %v, want %v", tc.name, got, tc.want)
		}
	}
}
