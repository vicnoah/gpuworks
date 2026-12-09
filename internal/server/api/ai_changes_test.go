package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/aihelper"
)

// The permission mode and the confirmed changes reach the service as the
// asker sent them; a missing mode is read-only, as before modes existed.
func TestAIAskForwardsPermissionModeAndConfirmedChanges(t *testing.T) {
	ai := &fakeAI{available: true, result: aihelper.Result{Answer: "ok"}}
	h, token := aiRouter(t, ai)
	if rec := aiDo(t, h, token, "POST", "/api/v1/ai/ask", `{"task":"ask","question":"q"}`); rec.Code != http.StatusOK || ai.req.Mode != aihelper.ModeReadOnly {
		t.Fatalf("no mode = %d %s mode %q", rec.Code, rec.Body, ai.req.Mode)
	}
	body := `{"task":"ask","permission_mode":"confirm","history":[{"role":"user","content":"scale it"},{"role":"assistant","content":"I will"}],` +
		`"confirm_actions":[{"method":"put","path":"/api/v1/deployments/3/replicas","body":{"replicas":2},"effect":"read","reason":"more load"},` +
		`{"method":"DELETE","path":"/api/v1/deployments/4"}]}`
	if rec := aiDo(t, h, token, "POST", "/api/v1/ai/ask", body); rec.Code != http.StatusOK {
		t.Fatalf("confirm = %d %s", rec.Code, rec.Body)
	}
	// The client's effect is not trusted: the change is classified again
	// when it is made.
	want := []aihelper.Action{
		{Method: "PUT", Path: "/api/v1/deployments/3/replicas", Body: json.RawMessage(`{"replicas":2}`), Reason: "more load"},
		{Method: "DELETE", Path: "/api/v1/deployments/4"},
	}
	if ai.req.Mode != aihelper.ModeConfirm || !reflect.DeepEqual(ai.req.Confirmed, want) || ai.req.Question != "" {
		t.Fatalf("forwarded mode %q confirmed %+v question %q", ai.req.Mode, ai.req.Confirmed, ai.req.Question)
	}
}

func TestAIAskRefusesUnusableModesAndConfirmedChanges(t *testing.T) {
	h, token := aiRouter(t, &fakeAI{available: true})
	six := strings.Repeat(`{"method":"POST","path":"/api/v1/deployments/1/stop"},`, 6)
	for body, want := range map[string]string{
		`{"task":"ask","question":"q","permission_mode":"yolo"}`:                                                                 `{"code":"AI_PERMISSION_MODE_INVALID","error":"unknown permission mode","params":{"mode":"yolo"}}`,
		`{"task":"ask","permission_mode":"read_only","confirm_actions":[{"method":"POST","path":"/api/v1/deployments/1/stop"}]}`: `{"code":"AI_CONFIRM_ACTIONS_INVALID","error":"confirmed changes need a permission mode that allows changes","params":{"reason":"read_only"}}`,
		`{"task":"ask","confirm_actions":[{"method":"POST","path":"/api/v1/deployments/1/stop"}]}`:                               `"params":{"reason":"read_only"}`,
		`{"task":"ask","permission_mode":"confirm","confirm_actions":[` + strings.TrimSuffix(six, ",") + `]}`:                    `{"code":"AI_CONFIRM_ACTIONS_INVALID","error":"too many confirmed changes","params":{"limit":5,"reason":"too_many"}}`,
		`{"task":"ask","permission_mode":"confirm","confirm_actions":[{"method":"GET","path":"/api/v1/nodes"}]}`:                 `"params":{"reason":"method"}`,
		`{"task":"ask","permission_mode":"confirm","confirm_actions":[{"method":"POST","path":"https://elsewhere/x"}]}`:          `"params":{"reason":"path"}`,
	} {
		rec := aiDo(t, h, token, "POST", "/api/v1/ai/ask", body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d %s, want %s", body, rec.Code, rec.Body, want)
		}
	}
	// A confirming follow-up needs no question of its own.
	if rec := aiDo(t, h, token, "POST", "/api/v1/ai/ask", `{"task":"ask","permission_mode":"auto_all","confirm_actions":[{"method":"POST","path":"/api/v1/deployments/1/stop"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("confirm without a question = %d %s", rec.Code, rec.Body)
	}
}

// The console learns the modes from /ai/available; a held change streams as
// an "action" event and a non-streamed answer lists it under pending.
func TestAIHeldChangesWire(t *testing.T) {
	held := aihelper.Action{Method: "POST", Path: "/api/v1/deployments/7/stop", Body: json.RawMessage(`{"drain":true}`), Effect: aihelper.EffectRecoverable, Reason: "frees the GPUs"}
	ai := &fakeAI{available: true, events: []aihelper.Event{
		{Kind: aihelper.EventAction, StepID: 1, Action: held},
		{Kind: aihelper.EventDone, Result: aihelper.Result{Calls: 2, Pending: []aihelper.Action{held}}},
	}, result: aihelper.Result{Answer: "stop it", Calls: 2, Pending: []aihelper.Action{held}}}
	h, token := aiRouter(t, ai)
	rec := aiStream(t, h, token, `{"task":"ask","question":"free a GPU","permission_mode":"confirm"}`)
	want := "event: action\ndata: {\"id\":1,\"method\":\"POST\",\"path\":\"/api/v1/deployments/7/stop\",\"body\":{\"drain\":true},\"effect\":\"recoverable\",\"reason\":\"frees the GPUs\"}\n\n"
	if !strings.Contains(rec.Body.String(), want) || strings.Index(rec.Body.String(), "event: action") > strings.Index(rec.Body.String(), "event: done") {
		t.Fatalf("stream = %s", rec.Body)
	}
	rec = aiDo(t, h, token, "POST", "/api/v1/ai/ask", `{"task":"ask","question":"free a GPU","permission_mode":"confirm"}`)
	if got := strings.TrimSpace(rec.Body.String()); got != `{"answer":"stop it","steps":[],"calls":2,"usage":{"prompt_tokens":0,"completion_tokens":0},"pending":[{"method":"POST","path":"/api/v1/deployments/7/stop","body":{"drain":true},"effect":"recoverable","reason":"frees the GPUs"}]}` {
		t.Fatalf("answer wire = %s", got)
	}
}
