package proto

import "testing"

// An instance claims its node's cards in every state but stopped, and when
// failed only while its sleep or wake order failed (phase sleep).
func TestInstanceClaimsCards(t *testing.T) {
	for _, state := range InstanceStates() {
		for _, phase := range []string{"", PhaseSleep, PhaseImagePull} {
			want := state != InstStopped && (state != InstFailed || phase == PhaseSleep)
			if got := InstanceClaimsCards(state, phase); got != want {
				t.Errorf("InstanceClaimsCards(%q, %q) = %v, want %v", state, phase, got, want)
			}
		}
	}
	for _, state := range []string{InstPending, InstStarting, InstRunning, InstDraining, InstRemoving, InstPendingRemoval} {
		if !InstanceClaimsCards(state, "") {
			t.Errorf("%s does not claim its cards", state)
		}
	}
	if InstanceClaimsCards(InstStopped, PhaseSleep) || InstanceClaimsCards(InstFailed, "") {
		t.Error("a stopped instance, or one failed outside a sleep, claims its cards")
	}
}
