//go:build linux && dqlite

package app

import (
	"sync/atomic"
	"testing"
)

// A business generation shares what lives for the member process with its
// closed member. Its forwarder answers rule 3 of ADR 0109 decision 13 by
// the upgrade hold, so a generation without the closed member's hold would
// answer no_known_leader and leader_unreachable with their own codes while
// the member reopens.
func TestBusinessGenerationSharesTheClosedMembersState(t *testing.T) {
	closed := &memberRuntime{refusals: newBusinessRefusals(), upgradeHold: newClusterUpgradeHold(nil),
		certificates: new(atomic.Pointer[memberCertificateRenewer]), route: &memberRoute{}}
	grace := &proofGrace{}
	gate := newBusinessHandlerGate()
	generation := closed.generationRuntime(nil, nil, true, grace, gate)
	switch {
	case generation.upgradeHold != closed.upgradeHold:
		t.Fatal("the generation has its own upgrade hold")
	case generation.refusals != closed.refusals:
		t.Fatal("the generation has its own refusal counts")
	case generation.certificates != closed.certificates:
		t.Fatal("the generation has its own certificate renewer")
	case generation.route != closed.route:
		t.Fatal("the generation has its own member route")
	case generation.gate != gate:
		t.Fatal("the generation does not borrow the closed member's gate")
	case generation.grace != grace || !generation.borrowed || !generation.holdScheduling:
		t.Fatalf("grace=%t borrowed=%t holdScheduling=%t", generation.grace == grace, generation.borrowed, generation.holdScheduling)
	}
}
