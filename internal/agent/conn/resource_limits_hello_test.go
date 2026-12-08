package conn

import (
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
)

// A node whose runtime enforces container limits declares the capability; one
// whose runtime cannot says why instead; a node that was not asked (no
// engine) says neither.
func TestHelloReportsResourceLimits(t *testing.T) {
	hello := helloFrom(t, &helloInventoryHandlers{limitsKnown: true})
	if !slices.Contains(hello.Caps, proto.CapLaunchResourceLimits) || hello.ResourceLimitsUnavailable != "" {
		t.Fatalf("enforcing node: caps %v reason %q", hello.Caps, hello.ResourceLimitsUnavailable)
	}
	hello = helloFrom(t, &helloInventoryHandlers{limitsKnown: true, limitsUnavailable: proto.ErrorResourceLimitsRuntimeUnsupported})
	if slices.Contains(hello.Caps, proto.CapLaunchResourceLimits) || hello.ResourceLimitsUnavailable != proto.ErrorResourceLimitsRuntimeUnsupported {
		t.Fatalf("runveil node: caps %v reason %q", hello.Caps, hello.ResourceLimitsUnavailable)
	}
	hello = helloFrom(t, &helloInventoryHandlers{})
	if slices.Contains(hello.Caps, proto.CapLaunchResourceLimits) || hello.ResourceLimitsUnavailable != "" {
		t.Fatalf("node without an engine: caps %v reason %q", hello.Caps, hello.ResourceLimitsUnavailable)
	}
}
