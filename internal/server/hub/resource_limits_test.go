package hub

import (
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
)

// What a hello says about container limits lives on the session the way caps
// do (ADR 0121 decision 7): the capability when the agent can enforce them,
// its reason code when it cannot. Nothing is stored, and a node without a
// session says nothing.
func TestHubKeepsWhyAnAgentCannotEnforceLimits(t *testing.T) {
	h := newTestHub(t)
	if got := h.ResourceLimitsUnavailable("no-such-node"); got != "" {
		t.Fatalf("an unconnected node says %q", got)
	}
	for _, hello := range []proto.Hello{
		{Caps: []string{proto.CapManagedDirs}, ResourceLimitsUnavailable: proto.ErrorResourceLimitsCgroupUnavailable},
		{Caps: []string{proto.CapManagedDirs, proto.CapLaunchResourceLimits}},
	} {
		n, token, err := h.store.CreateNodePending("limits-" + hello.ResourceLimitsUnavailable)
		if err != nil {
			t.Fatal(err)
		}
		hello.ProtoMin, hello.ProtoMax, hello.NodeToken, hello.Version = 1, 1, token, "v1"
		if _, _, err := helloHandshakePeer(t, h, "", hello); err != nil {
			t.Fatal(err)
		}
		if got := h.ResourceLimitsUnavailable(n.UUID); got != hello.ResourceLimitsUnavailable {
			t.Fatalf("reason = %q, want %q", got, hello.ResourceLimitsUnavailable)
		}
		if enforces := slices.Contains(h.NodeCaps(n.UUID), proto.CapLaunchResourceLimits); enforces != (hello.ResourceLimitsUnavailable == "") {
			t.Fatalf("caps = %v", h.NodeCaps(n.UUID))
		}
	}
}
