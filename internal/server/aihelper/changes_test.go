package aihelper

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// writingAPI is an APIReader and APIWriter over a fixed route table, the
// way the api package's reader classifies: unknown and kept routes refused,
// everything else classified by its effect. It records what it sends and
// fails the paths in fail, as a handler answering an error would.
type writingAPI struct {
	*fakeAPI
	effects map[string]Effect // "METHOD pattern"
	fail    map[string]int    // path to the status it answers
	mu      sync.Mutex
	sent    []string // "METHOD path?query body"
}

func newWritingAPI() *writingAPI {
	return &writingAPI{fakeAPI: newFakeAPI(), effects: map[string]Effect{
		"POST /api/v1/evaluate":                 EffectRead,
		"PUT /api/v1/deployments/{id}/replicas": EffectRecoverable,
		"POST /api/v1/deployments/{id}/stop":    EffectRecoverable,
		"DELETE /api/v1/deployments/{id}":       EffectIrreversible,
	}, fail: map[string]int{}}
}

func (w *writingAPI) pattern(method, path string) string {
	for key := range w.effects {
		m, p, _ := strings.Cut(key, " ")
		if m != method {
			continue
		}
		ps, ss := strings.Split(p, "/"), strings.Split(path, "/")
		if len(ps) != len(ss) {
			continue
		}
		match := true
		for i := range ps {
			if ps[i] != ss[i] && !strings.HasPrefix(ps[i], "{") {
				match = false
			}
		}
		if match {
			return p
		}
	}
	return ""
}

func (w *writingAPI) Classify(method, path string, _ url.Values) (string, Effect, error) {
	if path == "/api/v1/apikeys" {
		return "", "", fmt.Errorf("%w: kept for the console", ErrNotChangeable)
	}
	p := w.pattern(method, path)
	if p == "" {
		return "", "", fmt.Errorf("%w: no %s endpoint %s", ErrNotChangeable, method, path)
	}
	return p, w.effects[method+" "+p], nil
}

func (w *writingAPI) Send(_ context.Context, method, path string, query url.Values, body []byte) (APIResponse, error) {
	if _, _, err := w.Classify(method, path, query); err != nil {
		return APIResponse{}, err
	}
	w.mu.Lock()
	w.sent = append(w.sent, strings.TrimSpace(method+" "+withQuery(path, query)+" "+string(body)))
	w.mu.Unlock()
	if status := w.fail[path]; status != 0 {
		resp := APIResponse{Status: status, Body: []byte(`{"code":"NOPE","error":"refused"}`)}
		if status == 400 {
			resp.Shape = "{replicas: integer}"
		}
		return resp, nil
	}
	return APIResponse{Status: 200, Body: []byte(`{"ok":true,"token":"secret-value"}`)}, nil
}

func (w *writingAPI) WriteRoutes() map[string]Effect { return w.effects }

func (w *writingAPI) sends() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.sent...)
}

func TestModesDecideByEffect(t *testing.T) {
	want := map[Mode][3]Decision{ // read, recoverable, irreversible
		ModeReadOnly:        {DecisionRun, DecisionRefuse, DecisionRefuse},
		ModeConfirm:         {DecisionRun, DecisionConfirm, DecisionConfirm},
		ModeAutoRecoverable: {DecisionRun, DecisionRun, DecisionConfirm},
		ModeAutoAll:         {DecisionRun, DecisionRun, DecisionRun},
		Mode("bogus"):       {DecisionRun, DecisionRefuse, DecisionRefuse},
	}
	for mode, w := range want {
		for i, e := range []Effect{EffectRead, EffectRecoverable, EffectIrreversible} {
			if got := mode.Decide(e); got != w[i] {
				t.Errorf("%s %s = %d, want %d", mode, e, got, w[i])
			}
		}
	}
	for s, ok := range map[string]bool{"": true, "read_only": true, "confirm": true, "auto_recoverable": true, "auto_all": true, "all": false} {
		if _, got := ParseMode(s); got != ok {
			t.Errorf("ParseMode(%q) ok = %v", s, got)
		}
	}
	if NewChangeGate("").Mode() != ModeReadOnly || NewChangeGate("bogus").Mode() != ModeReadOnly {
		t.Fatal("an unknown mode must be read-only")
	}
}

func changeArgs(method, path, body string) string {
	if body == "" {
		return fmt.Sprintf(`{"method":%q,"path":%q,"reason":"because"}`, method, path)
	}
	return fmt.Sprintf(`{"method":%q,"path":%q,"body":%s,"reason":"because"}`, method, path, body)
}

func TestChangeToolRunsHoldsOrRefusesByMode(t *testing.T) {
	for _, c := range []struct {
		mode                   Mode
		method, path           string
		wantSent, wantHeld     int
		wantErr, wantAnswerHas string
	}{
		{ModeConfirm, "PUT", "/api/v1/deployments/3/replicas", 0, 1, "", "held for the user's confirmation as change #1"},
		{ModeAutoRecoverable, "PUT", "/api/v1/deployments/3/replicas", 1, 0, "", "done (HTTP 200)"},
		{ModeAutoRecoverable, "DELETE", "/api/v1/deployments/3", 0, 1, "", "held"},
		{ModeAutoAll, "DELETE", "/api/v1/deployments/3", 1, 0, "", "done (HTTP 200)"},
		{ModeReadOnly, "DELETE", "/api/v1/deployments/3", 0, 0, "may not change anything", ""},
		{ModeAutoAll, "POST", "/api/v1/apikeys", 0, 0, "kept for the console", ""},
		{ModeAutoAll, "POST", "/api/v1/nope", 0, 0, "no POST endpoint", ""},
		{ModeAutoAll, "GET", "/api/v1/nodes", 0, 0, "read with call_api", ""},
	} {
		api := newWritingAPI()
		gate := NewChangeGate(c.mode)
		ctx := WithChangeGate(context.Background(), gate)
		out, err := ChangeTool().Call(ctx, apiEnv{api}, json.RawMessage(changeArgs(c.method, c.path, `{"replicas":2}`)))
		name := fmt.Sprintf("%s %s %s", c.mode, c.method, c.path)
		switch {
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
			t.Errorf("%s: err %v, want %q", name, err, c.wantErr)
		case c.wantErr == "" && (err != nil || !strings.Contains(out, c.wantAnswerHas)):
			t.Errorf("%s: %q %v, want %q", name, out, err, c.wantAnswerHas)
		}
		if len(api.sends()) != c.wantSent || len(gate.Pending()) != c.wantHeld {
			t.Errorf("%s: sent %v held %v", name, api.sends(), gate.Pending())
		}
		if strings.Contains(out, "secret-value") {
			t.Errorf("%s: a change's answer is not redacted: %s", name, out)
		}
	}
	// A held change keeps what the asker needs to confirm it.
	gate := NewChangeGate(ModeConfirm)
	_, _ = ChangeTool().Call(WithChangeGate(context.Background(), gate), apiEnv{newWritingAPI()},
		json.RawMessage(`{"method":"put","path":"deployments/3/replicas","query":{"force":true},"body":{"replicas":2},"reason":" more load "}`))
	held := gate.Pending()
	if len(held) != 1 || held[0].Method != "PUT" || held[0].Path != "/api/v1/deployments/3/replicas?force=true" || string(held[0].Body) != `{"replicas":2}` ||
		held[0].Effect != EffectRecoverable || held[0].Reason != "more load" {
		t.Fatalf("held = %+v", held)
	}
}

func TestChangeGateHoldsOneCardAtMost(t *testing.T) {
	gate := NewChangeGate(ModeConfirm)
	ctx := WithChangeGate(context.Background(), gate)
	api := newWritingAPI()
	for i := 0; i < maxPendingActions; i++ {
		if _, err := ChangeTool().Call(ctx, apiEnv{api}, json.RawMessage(changeArgs("POST", fmt.Sprintf("/api/v1/deployments/%d/stop", i), ""))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ChangeTool().Call(ctx, apiEnv{api}, json.RawMessage(changeArgs("POST", "/api/v1/deployments/9/stop", ""))); err == nil || !strings.Contains(err.Error(), "already wait") {
		t.Fatalf("sixth held change: %v", err)
	}
}

// call_api runs previews in every mode and refuses a change, pointing at
// change_api - or, in read-only mode, at telling the user.
func TestCallAPIRunsPreviewsOnly(t *testing.T) {
	api := newWritingAPI()
	run := func(mode Mode, args string) (string, error) {
		return callAPI(WithChangeGate(context.Background(), NewChangeGate(mode)), apiEnv{api}, json.RawMessage(args))
	}
	if out, err := run(ModeReadOnly, `{"path":"/api/v1/evaluate","method":"POST","body":{"model_id":1}}`); err != nil || !strings.Contains(out, "ok") {
		t.Fatalf("preview = %q %v", out, err)
	}
	if got := api.sends(); len(got) != 1 || got[0] != `POST /api/v1/evaluate {"model_id":1}` {
		t.Fatalf("sent %v", got)
	}
	if out, _ := run(ModeReadOnly, `{"path":"/api/v1/evaluate","method":"POST","body":{}}`); strings.Contains(out, "secret-value") {
		t.Fatalf("preview answer not redacted: %s", out)
	}
	if _, err := run(ModeReadOnly, `{"path":"/api/v1/deployments/3","method":"DELETE"}`); err == nil || !strings.Contains(err.Error(), "tell the user what to change") {
		t.Fatalf("read-only change: %v", err)
	}
	if _, err := run(ModeAutoAll, `{"path":"/api/v1/deployments/3/replicas","method":"PUT","body":{}}`); err == nil || !strings.Contains(err.Error(), "use change_api") {
		t.Fatalf("change through call_api: %v", err)
	}
	if n := len(api.sends()); n != 2 {
		t.Fatalf("a refused change was sent: %v", api.sends())
	}
}

func TestSearchAPIListsWritesWithTheirEffects(t *testing.T) {
	api := newWritingAPI()
	out, err := callBuiltin("search_api", apiEnv{api}, `{"query":"deployment replicas"}`)
	if err != nil || !strings.Contains(out, "PUT /api/v1/deployments/{id}/replicas [recoverable] — ") {
		t.Fatalf("search = %s %v", out, err)
	}
	if out, _ := callBuiltin("search_api", apiEnv{api.fakeAPI}, `{"query":"deployment replicas"}`); strings.Contains(out, "[recoverable]") {
		t.Fatalf("a reader without a writer listed writes: %s", out)
	}
}

func toolTurnCalls(calls ...string) string { return toolTurn(calls...) }

// In confirm mode a change is held, the answer closes with a note asking for
// a summary (no tools offered), and the held changes come back with it.
func TestRunClosesTheAnswerWhenChangesAreHeld(t *testing.T) {
	l := &llm{t: t, turns: []string{
		toolTurnCalls(call("a", "change_api", changeArgs("PUT", "/api/v1/deployments/3/replicas", `{"replicas":2}`)),
			call("b", "change_api", changeArgs("DELETE", "/api/v1/deployments/4", ""))),
		answerTurn("Scaling 3 to 2 replicas and deleting 4 - confirm below."),
	}}
	srv := l.server()
	defer srv.Close()
	api := newWritingAPI()
	r := NewRunner(NewClient(Endpoint{BaseURL: srv.URL}, "127.0.0.1"), apiEnv{api}).WithChanges(NewChangeGate(ModeConfirm))
	res, err := r.Run(context.Background(), "sys", "free GPUs", DefaultMaxSteps)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Pending) != 2 || res.Pending[0].Method != "PUT" || res.Pending[1].Effect != EffectIrreversible || res.Answer == "" || res.Calls != 2 {
		t.Fatalf("res = %+v", res)
	}
	if len(api.sends()) != 0 {
		t.Fatalf("a held change ran: %v", api.sends())
	}
	last := l.reqs[1]
	if len(last.Tools) != 0 || !strings.Contains(last.Messages[len(last.Messages)-1].Content, "held for the user's confirmation") {
		t.Fatalf("closing call: tools %d, last message %q", len(last.Tools), last.Messages[len(last.Messages)-1].Content)
	}
	offered := map[string]bool{}
	for _, d := range l.reqs[0].Tools {
		offered[d.Function.Name] = true
	}
	if !offered[ChangeToolName] || !offered["call_api"] {
		t.Fatalf("tools offered = %v", offered)
	}
}

func TestRunOffersNoChangeToolReadOnly(t *testing.T) {
	l := &llm{t: t, turns: []string{answerTurn("Scale it to 2 in the console.")}}
	srv := l.server()
	defer srv.Close()
	r := NewRunner(NewClient(Endpoint{BaseURL: srv.URL}, "127.0.0.1"), apiEnv{newWritingAPI()}).WithChanges(NewChangeGate(ModeReadOnly))
	if _, err := r.Run(context.Background(), "sys", "q", DefaultMaxSteps); err != nil {
		t.Fatal(err)
	}
	for _, d := range l.reqs[0].Tools {
		if d.Function.Name == ChangeToolName {
			t.Fatal("read-only mode offered change_api")
		}
	}
}

// In auto_recoverable mode a recoverable change runs and the loop goes on.
func TestRunMakesRecoverableChangesInAutoMode(t *testing.T) {
	l := &llm{t: t, turns: []string{
		toolTurnCalls(call("a", "change_api", changeArgs("POST", "/api/v1/deployments/3/stop", ""))),
		answerTurn("Stopped."),
	}}
	srv := l.server()
	defer srv.Close()
	api := newWritingAPI()
	res, err := NewRunner(NewClient(Endpoint{BaseURL: srv.URL}, "127.0.0.1"), apiEnv{api}).WithChanges(NewChangeGate(ModeAutoRecoverable)).
		Run(context.Background(), "sys", "q", DefaultMaxSteps)
	if err != nil || res.Answer != "Stopped." || len(res.Pending) != 0 || len(res.Steps) != 1 || res.Steps[0].Error != "" {
		t.Fatalf("res %+v err %v", res, err)
	}
	if got := api.sends(); len(got) != 1 || got[0] != "POST /api/v1/deployments/3/stop" {
		t.Fatalf("sent %v", got)
	}
	if !strings.Contains(l.reqs[1].Messages[len(l.reqs[1].Messages)-1].Content, "done (HTTP 200)") {
		t.Fatalf("the model did not get the change's result: %+v", l.reqs[1].Messages)
	}
}

// Confirmed changes run first, in order, as the model's own calls; the
// first that fails stops the rest; the model then continues the task.
func TestRunMakesConfirmedChangesFirstAndStopsAtAFailure(t *testing.T) {
	l := &llm{t: t, turns: []string{answerTurn("Replica scaled; stop failed, so 5 was not deleted.")}}
	srv := l.server()
	defer srv.Close()
	api := newWritingAPI()
	api.fail["/api/v1/deployments/4/stop"] = 409
	confirmed := []Action{
		{Method: "PUT", Path: "/api/v1/deployments/3/replicas", Body: json.RawMessage(`{"replicas":2}`), Reason: "load"},
		{Method: "POST", Path: "/api/v1/deployments/4/stop"},
		{Method: "DELETE", Path: "/api/v1/deployments/5"},
	}
	res, err := NewRunner(NewClient(Endpoint{BaseURL: srv.URL}, "127.0.0.1"), apiEnv{api}).WithChanges(NewChangeGate(ModeConfirm)).
		WithConfirmed(confirmed, "and then?").
		run(context.Background(), Conversation("sys", "seed", []Message{{Role: "user", Content: "do it"}, {Role: "assistant", Content: "confirm below"}}, ""), DefaultMaxSteps, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := api.sends(); len(got) != 2 || got[0] != `PUT /api/v1/deployments/3/replicas {"replicas":2}` || got[1] != "POST /api/v1/deployments/4/stop" {
		t.Fatalf("sent %v", got)
	}
	if len(res.Steps) != 3 || res.Steps[0].Error != "" || !strings.Contains(res.Steps[1].Error, "HTTP 409") || !strings.Contains(res.Steps[2].Error, "not run") {
		t.Fatalf("steps = %+v", res.Steps)
	}
	msgs := l.reqs[0].Messages
	n := len(msgs)
	if msgs[n-5].Role != "assistant" || len(msgs[n-5].ToolCalls) != 3 || msgs[n-5].ToolCalls[0].Function.Name != ChangeToolName ||
		msgs[n-4].Role != "tool" || msgs[n-1].Role != "user" || !strings.Contains(msgs[n-1].Content, "confirmed") || !strings.HasSuffix(msgs[n-1].Content, "and then?") {
		t.Fatalf("laid out as %+v", msgs[n-5:])
	}
	// A confirmed change is classified again: one kept for the console
	// does not run even though the asker sent it.
	api2 := newWritingAPI()
	res, _ = NewRunner(NewClient(Endpoint{BaseURL: srv.URL}, "127.0.0.1"), apiEnv{api2}).WithChanges(NewChangeGate(ModeConfirm)).
		WithConfirmed([]Action{{Method: "POST", Path: "/api/v1/apikeys"}}, "").
		run(context.Background(), Conversation("sys", "seed", nil, ""), 0, nil)
	if len(api2.sends()) != 0 || len(res.Steps) != 1 || !strings.Contains(res.Steps[0].Error, "kept for the console") {
		t.Fatalf("kept route confirmed: sent %v steps %+v", api2.sends(), res.Steps)
	}
}

// Streamed, each held change is heard as it is held.
func TestRunStreamReportsHeldChanges(t *testing.T) {
	args, _ := json.Marshal(changeArgs("POST", "/api/v1/deployments/3/stop", ""))
	srv, _ := sseServer(t,
		frames(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"change_api","arguments":`+string(args)+`}}]},"finish_reason":"tool_calls"}]}`, `[DONE]`),
		frames(`{"choices":[{"delta":{"content":"Stop 3? Confirm below."},"finish_reason":"stop"}]}`, `[DONE]`),
	)
	var heard []string
	res, err := NewRunner(NewClient(Endpoint{BaseURL: srv.URL}, "127.0.0.1"), apiEnv{newWritingAPI()}).WithChanges(NewChangeGate(ModeConfirm)).
		RunStream(context.Background(), "sys", "q", DefaultMaxSteps, Observer{Action: func(id int, a Action) {
			heard = append(heard, fmt.Sprintf("%d %s %s %s", id, a.Method, a.Path, a.Effect))
		}})
	if err != nil || len(heard) != 1 || heard[0] != "1 POST /api/v1/deployments/3/stop recoverable" || len(res.Pending) != 1 || res.Answer != "Stop 3? Confirm below." {
		t.Fatalf("heard %v res %+v err %v", heard, res, err)
	}
}

func TestPermissionPromptNamesTheMode(t *testing.T) {
	for mode, phrase := range map[Mode]string{
		ModeReadOnly:        "You cannot change anything",
		ModeConfirm:         "in one turn",
		ModeAutoRecoverable: "recoverable changes run at once",
		ModeAutoAll:         "every change runs at once",
		"":                  "You cannot change anything",
	} {
		if got := WithPermissionMode("base", mode); !strings.HasPrefix(got, "base") || !strings.Contains(got, phrase) {
			t.Errorf("%q: %s", mode, got)
		}
	}
}

// A route that refuses a body hands the model the body's shape the first
// time in an answer, not again: a wrong guess is corrected at once without
// the shape riding along every retry.
func TestRefusedChangeShowsTheBodyShapeOncePerAnswer(t *testing.T) {
	api := newWritingAPI()
	api.fail["/api/v1/deployments/3/replicas"] = 400
	ctx := WithChangeGate(context.Background(), NewChangeGate(ModeAutoAll))
	args := json.RawMessage(changeArgs("PUT", "/api/v1/deployments/3/replicas", `{"count":2}`))
	_, first := ChangeTool().Call(ctx, apiEnv{api}, args)
	_, second := ChangeTool().Call(ctx, apiEnv{api}, args)
	shape := "The body PUT /api/v1/deployments/{id}/replicas takes (keys and JSON types): {replicas: integer}"
	if first == nil || !strings.Contains(first.Error(), "HTTP 400") || !strings.Contains(first.Error(), shape) {
		t.Fatalf("first refusal = %v", first)
	}
	if second == nil || strings.Contains(second.Error(), "takes (keys") {
		t.Fatalf("second refusal repeats the shape: %v", second)
	}
	// A new answer shows it again; previews through call_api do the same.
	ctx = WithChangeGate(context.Background(), NewChangeGate(ModeReadOnly))
	api.effects["PUT /api/v1/deployments/{id}/replicas"] = EffectRead
	if _, err := callAPI(ctx, apiEnv{api}, json.RawMessage(`{"path":"/api/v1/deployments/3/replicas","method":"PUT","body":{}}`)); err == nil || !strings.Contains(err.Error(), shape) {
		t.Fatalf("preview refusal = %v", err)
	}
}

// Once a change waits for the user, a later change of the same answer may
// depend on it: it waits too, even one the mode would run, and nothing runs.
func TestAChangeAfterAHeldOneWaitsToo(t *testing.T) {
	api := newWritingAPI()
	gate := NewChangeGate(ModeAutoRecoverable)
	ctx := WithChangeGate(context.Background(), gate)
	if _, err := ChangeTool().Call(ctx, apiEnv{api}, json.RawMessage(changeArgs("DELETE", "/api/v1/deployments/4", ""))); err != nil {
		t.Fatal(err)
	}
	out, err := ChangeTool().Call(ctx, apiEnv{api}, json.RawMessage(changeArgs("POST", "/api/v1/deployments/3/stop", "")))
	if err != nil || !strings.Contains(out, "held for the user's confirmation as change #2") {
		t.Fatalf("recoverable change after a held one = %q %v", out, err)
	}
	if len(api.sends()) != 0 || len(gate.Pending()) != 2 {
		t.Fatalf("sent %v held %v", api.sends(), gate.Pending())
	}
	// A preview still runs: it changes nothing.
	if _, err := callAPI(ctx, apiEnv{api}, json.RawMessage(`{"path":"/api/v1/evaluate","method":"POST","body":{}}`)); err != nil || len(api.sends()) != 1 {
		t.Fatalf("preview after a held change: %v sent %v", err, api.sends())
	}
}
