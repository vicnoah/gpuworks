package app

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/aihelper"
)

// stopOnlyAPI is an asker's API that may change one thing: stopping a
// deployment, a recoverable change. It records what it is sent.
type stopOnlyAPI struct {
	recordingAPI
	sent []string
}

func (s *stopOnlyAPI) Classify(method, path string, _ url.Values) (string, aihelper.Effect, error) {
	if method == "POST" && strings.HasPrefix(path, "/api/v1/deployments/") && strings.HasSuffix(path, "/stop") {
		return "/api/v1/deployments/{id}/stop", aihelper.EffectRecoverable, nil
	}
	return "", "", aihelper.ErrNotChangeable
}

func (s *stopOnlyAPI) Send(_ context.Context, method, path string, q url.Values, _ []byte) (aihelper.APIResponse, error) {
	if _, _, err := s.Classify(method, path, q); err != nil {
		return aihelper.APIResponse{}, err
	}
	s.sent = append(s.sent, method+" "+path)
	return aihelper.APIResponse{Status: 200, Body: []byte(`{"state":"stopping"}`)}, nil
}

func (s *stopOnlyAPI) WriteRoutes() map[string]aihelper.Effect {
	return map[string]aihelper.Effect{"POST /api/v1/deployments/{id}/stop": aihelper.EffectRecoverable}
}

const stopCall = `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"change_api","arguments":"{\"method\":\"POST\",\"path\":\"/api/v1/deployments/9/stop\",\"reason\":\"frees its GPUs\"}"}}]},"finish_reason":"tool_calls"}]}`

// The asker's mode reaches the model - in its system prompt and the tools
// offered - and a change held for confirmation streams as an action event
// before done; confirming it on a follow-up makes it and hands the result back.
func TestAskHoldsChangesInConfirmModeAndMakesThemOnceConfirmed(t *testing.T) {
	f := newAIFixture(t, "app_ai_changes")
	llm := &scriptedLLM{turns: []string{
		sseTurn(stopCall),
		sseTurn(`{"choices":[{"delta":{"content":"Stopping 9 frees 2 GPUs; confirm below."},"finish_reason":"stop"}]}`),
		sseTurn(`{"choices":[{"delta":{"content":"9 is stopping."},"finish_reason":"stop"}]}`),
	}}
	f.configureLLM(t, llm)
	api := &stopOnlyAPI{}
	events, err := f.ai.AskStream(context.Background(), aihelper.AskRequest{Task: aihelper.TaskAsk, Question: "free 2 GPUs", Locale: "en", API: api, Mode: aihelper.ModeConfirm})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	var held aihelper.Action
	for _, ev := range collect(t, events) {
		kinds = append(kinds, string(ev.Kind))
		if ev.Kind == aihelper.EventAction {
			held = ev.Action
		}
	}
	if got := strings.Join(kinds, ","); got != "step,action,step,text,done" {
		t.Fatalf("events %s", got)
	}
	if held.Method != "POST" || held.Path != "/api/v1/deployments/9/stop" || held.Effect != aihelper.EffectRecoverable || held.Reason != "frees its GPUs" || len(api.sent) != 0 {
		t.Fatalf("held %+v sent %v", held, api.sent)
	}
	system := llm.reqs[0].Messages[0].Content
	offered := map[string]bool{}
	for _, d := range llm.reqs[0].Tools {
		offered[d.Function.Name] = true
	}
	if !strings.Contains(system, "Permission mode: every change needs the user's confirmation") || !offered["change_api"] {
		t.Fatalf("mode not given to the model: tools %v", offered)
	}

	res, err := f.ai.Ask(context.Background(), aihelper.AskRequest{Task: aihelper.TaskAsk, Locale: "en", API: api, Mode: aihelper.ModeConfirm,
		History:   []aihelper.Message{{Role: "user", Content: "free 2 GPUs"}, {Role: "assistant", Content: "Stopping 9 frees 2 GPUs; confirm below."}},
		Confirmed: []aihelper.Action{{Method: "POST", Path: "/api/v1/deployments/9/stop", Reason: "frees its GPUs"}}})
	if err != nil || res.Answer != "9 is stopping." || len(api.sent) != 1 || api.sent[0] != "POST /api/v1/deployments/9/stop" || len(res.Steps) != 1 {
		t.Fatalf("confirmed: res %+v sent %v err %v", res, api.sent, err)
	}
	last := llm.reqs[2].Messages
	if !strings.Contains(last[len(last)-2].Content, `"state":"stopping"`) || !strings.Contains(last[len(last)-1].Content, "The user confirmed") {
		t.Fatalf("confirmed change not handed back: %+v", last[len(last)-3:])
	}
}

// Without a mode an ask is read-only: no change tool, and the prompt says so.
func TestAskWithoutAModeIsReadOnly(t *testing.T) {
	f := newAIFixture(t, "app_ai_changes_readonly")
	llm := &scriptedLLM{turns: []string{finalTurn}}
	f.configureLLM(t, llm)
	if _, err := f.ai.Ask(context.Background(), aihelper.AskRequest{Task: aihelper.TaskAsk, Question: "scale 9", Locale: "en", API: &stopOnlyAPI{}}); err != nil {
		t.Fatal(err)
	}
	for _, d := range llm.reqs[0].Tools {
		if d.Function.Name == "change_api" {
			t.Fatal("change_api offered without a mode")
		}
	}
	if !strings.Contains(llm.reqs[0].Messages[0].Content, "Permission mode: read only") {
		t.Fatal("the read-only mode is not in the prompt")
	}
}
