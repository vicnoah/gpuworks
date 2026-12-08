package controller

import (
	"encoding/json"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/pdmode"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// The rebuild and give-up entries carry the failed attempt's coded reason,
// so the timeline and the scheduling history word it in the reader's
// language (ADR 0067); the English reason stays the fallback.
func TestRebuildAndGiveUpCarryTheAttemptsCodedFailure(t *testing.T) {
	f := newPDFixture(t, "retry_failure_code", twoPrefillOneDecode)
	f.ctrl.Retries().Set(0, 2)
	exit := 1
	failure := proto.RuntimeFailure{
		Code: proto.ErrorContainerExited, Phase: proto.PhaseHealthCheck, ExitCode: &exit,
		Causes:   []proto.FailureCause{{Code: "KV_OFFLOAD_UNSUPPORTED", Evidence: []string{"AssertionError"}}},
		Evidence: []string{"AssertionError"},
	}
	decode := decodeOf(f.reconcile(t))
	if err := f.st.SetInstanceFailed(decode.UUID, failure, "container exited (code 1): AssertionError"); err != nil {
		t.Fatal(err)
	}
	retry := decode
	for _, inst := range f.reconcile(t) {
		if inst.Role == pdmode.RoleDecode && inst.UUID != decode.UUID {
			retry = inst
		}
	}
	if retry.UUID == decode.UUID {
		t.Fatal("the failed decode was not rebuilt")
	}
	assertEventFailure(t, f.st, decode.UUID, store.EventReplicaRebuilt, failure)

	if err := f.st.SetInstanceFailed(retry.UUID, failure, "container exited (code 1): AssertionError"); err != nil {
		t.Fatal(err)
	}
	f.reconcile(t)
	assertEventFailure(t, f.st, retry.UUID, store.EventUnitRetryExhausted, failure)
}

// An attempt whose row has no coded reason (an older agent's report) gives
// entries with the English reason only: nothing is invented.
func TestGiveUpOfAnUncodedAttemptCarriesNoFailure(t *testing.T) {
	f := newPDFixture(t, "retry_failure_uncoded", twoPrefillOneDecode)
	f.ctrl.Retries().Set(0, 1)
	decode := decodeOf(f.reconcile(t))
	if err := f.st.DB().Model(&store.Instance{}).Where("uuid = ?", decode.UUID).Updates(map[string]any{"state": proto.InstFailed, "message": "engine exited"}).Error; err != nil {
		t.Fatal(err)
	}
	f.reconcile(t)
	events, err := f.st.InstanceEventsByUUID(decode.UUID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range events {
		if ev.Code != store.EventUnitRetryExhausted {
			continue
		}
		found = true
		params := eventParams(ev)
		if store.EventFailure(params) != nil || params["reason"] != "engine exited" {
			t.Fatalf("give-up of an uncoded attempt = %s", ev.Data)
		}
	}
	if !found {
		t.Fatal("no give-up recorded")
	}
}

func decodeOf(insts []store.Instance) store.Instance {
	for _, inst := range insts {
		if inst.Role == pdmode.RoleDecode {
			return inst
		}
	}
	return store.Instance{}
}

func assertEventFailure(t *testing.T, st *store.Store, uuid, code string, want proto.RuntimeFailure) {
	t.Helper()
	events, err := st.InstanceEventsByUUID(uuid, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if ev.Code != code {
			continue
		}
		got := store.EventFailure(eventParams(ev))
		if got == nil || got.Code != want.Code || got.ExitCode == nil || *got.ExitCode != *want.ExitCode ||
			len(got.Causes) != 1 || got.Causes[0].Code != want.Causes[0].Code {
			t.Fatalf("%s on %s = %s, want the attempt's coded failure", code, uuid, ev.Data)
		}
		if eventParams(ev)["reason"] != "container exited (code 1): AssertionError" {
			t.Fatalf("%s lost its English fallback: %s", code, ev.Data)
		}
		return
	}
	t.Fatalf("no %s on %s", code, uuid)
}

func eventParams(ev store.InstanceEvent) map[string]any {
	params := map[string]any{}
	_ = json.Unmarshal([]byte(ev.Data), &params)
	return params
}
