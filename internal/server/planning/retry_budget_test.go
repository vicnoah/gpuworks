package planning

import (
	"fmt"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

func attempt(uuid string, at time.Time, message string) store.Instance {
	return store.Instance{UUID: uuid, State: proto.InstFailed, Message: message, CreatedAt: at}
}

// The budget skips the oldest FreePortRefusals refusals, whatever order the
// rows come in, and charges every other failure: a later refusal, a failure
// that started something, and the old ENGINE_PORT_IN_USE text. These rows
// come from an agent that predates RuntimeFailure: message only.
func TestChargedAttemptsSkipTheFirstPortRefusals(t *testing.T) {
	base := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	refused := func(i int) store.Instance {
		return attempt(fmt.Sprintf("r%d", i), base.Add(time.Duration(i)*time.Second), fmt.Sprintf("%s: port %d is already in use on this node; nothing was started", proto.ErrorEnginePortRefused, 30000+i))
	}
	var attempts []store.Instance
	for i := FreePortRefusals + 1; i >= 0; i-- { // newest first: order must not matter
		attempts = append(attempts, refused(i))
	}
	attempts = append(attempts,
		attempt("pull", base.Add(-time.Minute), "image pull timed out"),
		attempt("legacy", base.Add(-2*time.Minute), proto.ErrorEnginePortInUse+": port 30000 is already in use on this node"),
	)
	charged := map[string]bool{}
	for _, inst := range ChargedAttempts(attempts) {
		charged[inst.UUID] = true
	}
	for i := 0; i <= FreePortRefusals+1; i++ {
		want := i >= FreePortRefusals
		if got := charged[fmt.Sprintf("r%d", i)]; got != want {
			t.Errorf("refusal %d charged = %v, want %v", i, got, want)
		}
	}
	if !charged["pull"] || !charged["legacy"] {
		t.Errorf("charged = %v, want the pull failure and the legacy text charged", charged)
	}
	if RetryAtOnce(attempts) {
		t.Error("RetryAtOnce after a charged refusal, want the backoff")
	}
	if !RetryAtOnce([]store.Instance{attempts[len(attempts)-1], refused(0)}) {
		t.Error("RetryAtOnce = false after a free refusal")
	}
	if RetryAtOnce(nil) || RetryAtOnce([]store.Instance{attempt("x", base, "engine exited")}) {
		t.Error("RetryAtOnce without a refusal")
	}
}

// A current agent's refusal is read by its code, whatever its message says;
// an attempt with another code is charged even if its message begins with
// the refusal's prefix.
func TestPortRefusalIsReadByItsCode(t *testing.T) {
	base := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	coded := func(uuid string, at time.Time, code, message string) store.Instance {
		in := attempt(uuid, at, message)
		in.RuntimeFailure = fmt.Sprintf(`{"code":%q,"port":30000}`, code)
		return in
	}
	attempts := []store.Instance{
		coded("refused", base, proto.ErrorEnginePortRefused, "port taken"),
		coded("exited", base.Add(time.Second), proto.ErrorContainerExited, proto.ErrorEnginePortRefused+": not really"),
	}
	charged := ChargedAttempts(attempts)
	if len(charged) != 1 || charged[0].UUID != "exited" {
		t.Fatalf("charged = %+v, want only the exit", charged)
	}
	if !RetryAtOnce(attempts[:1]) || RetryAtOnce(attempts) {
		t.Fatal("RetryAtOnce does not follow the newest attempt's code")
	}
}

// An attempt killed for memory at its memory limit while it started spends
// the whole budget at once (ADR 0121, amendment of 2026-12-06): the same
// limit kills the same launch at the same point again. A kill while serving
// or in a sleep order, an old row without a phase, a kill without a limit
// and an exit under a limit keep the ordinary budget. Each row is what the
// store holds: the launch snapshot and the coded failure as JSON.
func TestAKillAtTheLimitWhileStartingSpendsTheWholeBudget(t *testing.T) {
	base := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	const limited = `{"launch":{"argv":null,"model_mount":"","resources":{"memory_bytes":6442450944,"memory_source":"deployment","cpu_source":"none"}}}`
	const unlimited = `{"launch":{"argv":null,"model_mount":""}}`
	row := func(spec, failure string) store.Instance {
		return store.Instance{UUID: "a", State: proto.InstFailed, CreatedAt: base, DesiredStateJSON: spec, RuntimeFailure: failure}
	}
	for _, tc := range []struct {
		name     string
		inst     store.Instance
		starting bool
		spent    bool
	}{
		{"killed in the prewarm at the limit", row(limited, `{"code":"CONTAINER_OOM_KILLED","oom_killed":true,"phase":"health_check"}`), true, true},
		{"killed loading at the limit", row(limited, `{"code":"CONTAINER_OOM_KILLED","oom_killed":true,"phase":"container_launch"}`), true, true},
		{"killed while serving at the limit", row(limited, `{"code":"CONTAINER_OOM_KILLED","oom_killed":true,"phase":"serving"}`), false, false},
		{"killed in a sleep order at the limit", row(limited, `{"code":"CONTAINER_OOM_KILLED","oom_killed":true,"phase":"sleep"}`), false, false},
		{"an old row without a phase", row(limited, `{"code":"CONTAINER_OOM_KILLED","oom_killed":true}`), false, false},
		{"killed starting without a limit", row(unlimited, `{"code":"CONTAINER_OOM_KILLED","oom_killed":true,"phase":"health_check"}`), true, false},
		{"exited starting at the limit", row(limited, `{"code":"CONTAINER_EXITED","phase":"health_check"}`), true, false},
		{"the old prewarm failure at the limit", row(limited, `{"code":"SLEEP_PREWARM_FAILED","phase":"health_check"}`), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := FailedStarting(*tc.inst.Failure()); got != tc.starting {
				t.Fatalf("FailedStarting = %v, want %v", got, tc.starting)
			}
			if got := AttemptsExhausted([]store.Instance{tc.inst}, UnitAttempts); got != tc.spent {
				t.Fatalf("one attempt exhausted the budget = %v, want %v", got, tc.spent)
			}
		})
	}
}
