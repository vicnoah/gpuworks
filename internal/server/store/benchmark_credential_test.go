package store

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// A queued run whose gateway credential no longer authenticates ends failed
// in the admission round with BENCHMARK_CREDENTIAL_EXPIRED and its reason
// (ADR 0124, 2026-12-04 amendment), conditionally on still being queued, and
// the origin it held in line is free for the run behind it in the same round.
func TestAdmissionRoundFailsAnExpiredCredential(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	holder := createRun(t, s, BenchmarkRun{Name: "holder", LoadOrigin: "server"}, BenchmarkConflictQueue)
	expired := createRun(t, s, BenchmarkRun{Name: "expired", LoadOrigin: "server"}, BenchmarkConflictQueue)
	behind := createRun(t, s, BenchmarkRun{Name: "behind", LoadOrigin: "server"}, BenchmarkConflictQueue)
	canceled := createRun(t, s, BenchmarkRun{Name: "canceled", LoadOrigin: "node-x"}, BenchmarkConflictQueue)
	if err := s.db.Model(&BenchmarkRun{}).Where("id = ?", canceled.ID).Updates(map[string]any{"state": "canceled", "admitted_at": nil}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.InTenant(DefaultTenantID).CancelBenchmarkRun(holder.ID, "canceled by user"); err != nil {
		t.Fatal(err)
	}
	out, err := s.AdmitBenchmarkRuns(BenchmarkAdmissionRound{
		Now: time.Now().UTC(), MaxWait: time.Hour,
		CredentialExpired: []BenchmarkCredentialExpired{{RunID: expired.ID, Reason: "account_locked"}, {RunID: canceled.ID, Reason: "session_ended"}},
		Admit:             []BenchmarkAdmission{{RunID: behind.ID, TargetSnapshot: `{"at":"admission"}`}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out.Failed, []uint{expired.ID}) || len(out.Admitted) != 1 || out.Admitted[0].ID != behind.ID {
		t.Fatalf("outcome %+v", out)
	}
	failed, err := s.GetBenchmarkRun(expired.ID)
	if err != nil {
		t.Fatal(err)
	}
	var progress proto.BenchmarkStatus
	if err := json.Unmarshal([]byte(failed.Progress), &progress); err != nil {
		t.Fatal(err)
	}
	if failed.State != "failed" || failed.Error != BenchmarkErrorCredentialExpired || progress.Code != BenchmarkErrorCredentialExpired || !reflect.DeepEqual(progress.Params, map[string]any{"reason": "account_locked"}) || failed.AdmittedAt != nil || failed.EndedAt == nil {
		t.Fatalf("expired credential: %+v progress %+v", failed, progress)
	}
	if still, _ := s.GetBenchmarkRun(canceled.ID); still.State != "canceled" || still.Error == BenchmarkErrorCredentialExpired {
		t.Fatalf("a run no longer queued was rewritten: %+v", still)
	}
}
