package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/sleep"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// A wake refused because other sleepers keep their residue on the card, with
// nothing awake there, names them and says what frees the memory (GWKS-686).
// It used to read "stop or sleep  first", naming nobody.
func TestAWakeShortOfMemoryOtherSleepersKeepNamesThem(t *testing.T) {
	f := newSleepFixture(t)
	sleeper := f.deployment(t, &store.Deployment{Name: "sleeper", ServedName: "sleeper", Engine: "vllm", Sleepable: true, DesiredSleep: 1})
	f.instance(t, sleeper, "sleeper-1", 1)
	big := f.deployment(t, &store.Deployment{Name: "big", ServedName: "big", Engine: "vllm", Sleepable: true, DesiredSleep: 1})
	f.instance(t, big, "big-1", 1)
	// The other sleeper measured a large residue: 6 GiB of the 24 GiB card.
	if err := f.st.DB().Model(&store.Instance{}).Where("uuid = ?", "big-1").Update("sleep_residue_bytes", int64(6)<<30).Error; err != nil {
		t.Fatal(err)
	}
	wf := wakeWaitFixture{sleepFixture: f, sleeper: sleeper}
	status, body := wf.deploymentCall(t, sleeper.ID, "")
	code, params := errorBody(t, body)
	if status != http.StatusConflict || code != ErrorWakeInsufficientGPUMemory {
		t.Fatalf("%d %s, want 409 %s", status, body, ErrorWakeInsufficientGPUMemory)
	}
	// The params the console reads, exactly as they go on the wire.
	wire := map[string]any{"held_by": params["held_by"], "can_yield": params["can_yield"], "occupants": params["occupants"], "sleepers": params["sleepers"]}
	if got, want := jsonOf(t, wire), `{"can_yield":false,"held_by":"sleepers","occupants":[],"sleepers":["big"]}`; got != want {
		t.Fatalf("wire params = %s, want %s", got, want)
	}
	if got := jsonOf(t, params["occupants"]); got != `[]` {
		t.Fatalf("occupants = %s, want []", got)
	}
	if got := jsonOf(t, params["sleepers"]); got != `["big"]` {
		t.Fatalf("sleepers = %s, want [\"big\"]", got)
	}
	// Putting occupants to sleep frees nothing here: the server says so.
	if params["can_yield"] != false {
		t.Fatalf("can_yield = %v, want false", params["can_yield"])
	}
	msg := messageOf(t, body)
	if strings.Contains(msg, "stop or sleep") || !strings.Contains(msg, "big") {
		t.Fatalf("message %q names nobody or still asks to sleep an occupant", msg)
	}
}

// A refusal neither an awake occupant nor another sleeper explains (the room
// went to replicas woken before it in the same request, or the card was not
// described) says so without a list.
func TestAWakeRefusalWithNobodyToNameSaysNoName(t *testing.T) {
	node := &store.Node{UUID: "n1", Hostname: "gpu3"}
	rec := httptest.NewRecorder()
	writeWakeRefusal(rec, []planning.WakeRefusal{{
		Node: node, Instances: []store.Instance{{UUID: "a-1"}},
		Verdict: sleep.Verdict{Shortfalls: []sleep.Shortfall{{GPUIndex: 0, NeedBytes: 9 << 30, FreeBytes: 0}}},
	}})
	code, params := errorBody(t, rec.Body.String())
	if rec.Code != http.StatusConflict || code != ErrorWakeInsufficientGPUMemory || params["held_by"] != planning.WakeHeldByUnknown || params["can_yield"] != false {
		t.Fatalf("%d %s, want 409 with held_by %q", rec.Code, rec.Body, planning.WakeHeldByUnknown)
	}
	if msg := messageOf(t, rec.Body.String()); strings.Contains(msg, "stop") || !strings.Contains(msg, "9.0 GiB short") {
		t.Fatalf("message %q", msg)
	}
	// Awake occupants keep the message they had, with held_by saying so.
	rec = httptest.NewRecorder()
	writeWakeRefusal(rec, []planning.WakeRefusal{{
		Node: node, Instances: []store.Instance{{UUID: "a-1"}},
		Verdict: sleep.Verdict{Shortfalls: []sleep.Shortfall{{GPUIndex: 0, NeedBytes: 9 << 30, FreeBytes: 0, Occupants: []string{"newcomer"}, Sleepers: []string{"big"}}}},
	}})
	_, params = errorBody(t, rec.Body.String())
	if params["held_by"] != planning.WakeHeldByOccupants || params["can_yield"] != true || !strings.Contains(messageOf(t, rec.Body.String()), "stop or sleep newcomer first") {
		t.Fatalf("occupant refusal = %s", rec.Body)
	}
}

// messageOf is the English fallback of an error response.
func messageOf(t *testing.T, body string) string {
	t.Helper()
	var out struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	return out.Error
}
