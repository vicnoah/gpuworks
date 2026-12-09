package store

import (
	"testing"
	"time"
)

// A recovery round is claimed with one conditional update on what the round
// read: of two servers that read the same node, one claims it. The probe
// times compare as instants whatever offset an earlier write stored, so a
// row written with a local time is claimable.
func TestClaimNodeRecoveryRoundGoesToOneReader(t *testing.T) {
	st := newTestStore(t)
	node, _, err := st.CreateNodePending("claim-node", "agent_dial")
	if err != nil {
		t.Fatal(err)
	}
	read, err := st.NodeByUUID(node.UUID)
	if err != nil || read.LastProbeAt != nil {
		t.Fatalf("fresh node = %+v, %v", read, err)
	}
	now := time.Date(2026, 12, 4, 10, 0, 0, 123456789, time.UTC)
	if claimed, err := st.ClaimNodeRecoveryRound(node.UUID, read.RecoveryAttempts, read.LastProbeAt, now); err != nil || !claimed {
		t.Fatalf("first claim = %v, %v", claimed, err)
	}
	if claimed, err := st.ClaimNodeRecoveryRound(node.UUID, read.RecoveryAttempts, read.LastProbeAt, now.Add(time.Second)); err != nil || claimed {
		t.Fatalf("a second reader of the same row claimed it: %v, %v", claimed, err)
	}
	got, _ := st.NodeByUUID(node.UUID)
	if got.RecoveryPhase != RecoveryPhaseProbing || got.LastProbeAt == nil || !got.LastProbeAt.Equal(now) {
		t.Fatalf("claimed node = phase %q probe %v", got.RecoveryPhase, got.LastProbeAt)
	}

	// A failed round written with a local-offset time, as the recoverer's
	// clock gives it.
	shanghai := time.FixedZone("CST", 8*3600)
	failedAt := time.Date(2026, 12, 4, 18, 1, 0, 987654321, shanghai)
	if err := st.SetNodeRecoveryPhase(node.UUID, RecoveryPhaseUnreachable, 1, &failedAt, RecoveryError{Code: "SSH_UNREACHABLE", Message: "no route"}); err != nil {
		t.Fatal(err)
	}
	read, _ = st.NodeByUUID(node.UUID)
	if claimed, err := st.ClaimNodeRecoveryRound(node.UUID, read.RecoveryAttempts, read.LastProbeAt, failedAt.Add(time.Minute)); err != nil || !claimed {
		t.Fatalf("claim after a local-time write = %v, %v (stored %v)", claimed, err, read.LastProbeAt)
	}
	got, _ = st.NodeByUUID(node.UUID)
	if got.RecoveryAttempts != 1 || got.LastRecoveryError != "" || got.LastRecoveryCode != "" {
		t.Fatalf("claimed node = %+v", got)
	}
	// A reader whose attempts are stale, or who saw no probe, claims nothing.
	if claimed, err := st.ClaimNodeRecoveryRound(node.UUID, 0, got.LastProbeAt, failedAt.Add(2*time.Minute)); err != nil || claimed {
		t.Fatalf("stale attempts claimed: %v, %v", claimed, err)
	}
	if claimed, err := st.ClaimNodeRecoveryRound(node.UUID, 1, nil, failedAt.Add(2*time.Minute)); err != nil || claimed {
		t.Fatalf("a reader that saw no probe claimed: %v, %v", claimed, err)
	}
	if claimed, err := st.ClaimNodeRecoveryRound("missing", 0, nil, now); err != nil || claimed {
		t.Fatalf("missing node = %v, %v", claimed, err)
	}
}

// A hold sets an unfinished batch's reason, clears it with empty ones, and
// leaves a finished batch's error as it ended.
func TestHoldBatchSetsAndClearsOnlyAnUnfinishedBatch(t *testing.T) {
	st := newTestStore(t)
	created := time.Now().UTC()
	if err := st.InTenant(DefaultTenantID).CreateBatch(newBatchRow("batch_held", 1, created), nil); err != nil {
		t.Fatal(err)
	}
	if err := st.HoldBatch("batch_held", "input_file_not_on_member", "elsewhere"); err != nil {
		t.Fatal(err)
	}
	got, _ := st.InTenant(DefaultTenantID).GetBatch("batch_held")
	if got.Status != BatchValidating || got.ErrorCode != "input_file_not_on_member" || got.ErrorMessage != "elsewhere" {
		t.Fatalf("held = %+v", got)
	}
	if err := st.HoldBatch("batch_held", "", ""); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.InTenant(DefaultTenantID).GetBatch("batch_held"); got.ErrorCode != "" || got.ErrorMessage != "" {
		t.Fatalf("cleared = %+v", got)
	}
	if err := st.FinishBatch("batch_held", BatchFinish{Status: BatchFailed, At: created, ErrorCode: "input_file_unreadable", ErrorMessage: "gone"}); err != nil {
		t.Fatal(err)
	}
	if err := st.HoldBatch("batch_held", "input_file_not_on_member", "elsewhere"); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.InTenant(DefaultTenantID).GetBatch("batch_held"); got.ErrorCode != "input_file_unreadable" {
		t.Fatalf("a finished batch's error was replaced: %+v", got)
	}
}
