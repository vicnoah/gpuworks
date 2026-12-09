package aihelper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// APIWriter is the part of an APIReader that makes non-GET requests: the
// previews call_api runs and the changes change_api makes. The api package's
// reader implements it; a reader without it offers reads alone.
type APIWriter interface {
	// Classify answers the route pattern a non-GET request matches and its
	// effect, or why the assistant may not make it (an ErrNotChangeable).
	Classify(method, path string, query url.Values) (pattern string, effect Effect, err error)
	// Send makes the request as the asking user. It classifies the request
	// again and refuses what Classify refuses.
	Send(ctx context.Context, method, path string, query url.Values, body []byte) (APIResponse, error)
	// WriteRoutes lists the non-GET routes the assistant may call, each
	// "METHOD pattern", with their effects.
	WriteRoutes() map[string]Effect
}

// APIResponse is the answer to a non-GET request.
type APIResponse struct {
	Status int
	Body   []byte
	// Shape is, for a request refused with 400, the keys and JSON types the
	// route's body takes, when the route says; empty otherwise.
	Shape string
}

// ErrNotChangeable is a request the assistant may not make whatever the
// mode: an unknown route, or one kept for the console.
var ErrNotChangeable = errors.New("not a route the assistant may call")

type changeGateKey struct{}

// WithChangeGate gives the tools of one answer the gate that decides its
// changes. Without one, change_api refuses every change.
func WithChangeGate(ctx context.Context, g *ChangeGate) context.Context {
	return context.WithValue(ctx, changeGateKey{}, g)
}

func changeGateFrom(ctx context.Context) *ChangeGate {
	g, _ := ctx.Value(changeGateKey{}).(*ChangeGate)
	return g
}

// writerOf is api's writer, or an error saying changes are unavailable.
func writerOf(api APIReader) (APIWriter, error) {
	if api == nil {
		return nil, errNoAPI
	}
	w, ok := api.(APIWriter)
	if !ok {
		return nil, errors.New("this request cannot make non-GET calls")
	}
	return w, nil
}

// preview runs a non-GET request that changes nothing (EffectRead). A
// refusal comes back as an error, with the route's body shape when shown.
func preview(ctx context.Context, api APIReader, method, path string, query url.Values, body json.RawMessage) (int, []byte, error) {
	w, err := writerOf(api)
	if err != nil {
		return 0, nil, err
	}
	pattern, effect, err := w.Classify(method, path, query)
	if err != nil {
		return 0, nil, err
	}
	if effect != EffectRead {
		if changeGateFrom(ctx).Mode() == ModeReadOnly {
			return 0, nil, fmt.Errorf("%s %s changes the platform (%s); in this conversation you may not change anything - tell the user what to change instead", method, pattern, effect)
		}
		return 0, nil, fmt.Errorf("%s %s changes the platform (%s); call_api only reads and previews - use change_api", method, pattern, effect)
	}
	resp, err := w.Send(ctx, method, path, query, bodyOrEmpty(body))
	if err != nil {
		return 0, nil, err
	}
	if resp.Status >= 400 {
		return 0, nil, refusal(ctx, method, pattern, resp)
	}
	return resp.Status, resp.Body, nil
}

// refusal is a refused request as the model reads it: the status and the
// answer, then - the first time the route refuses a body in this answer - the
// keys and types its body takes, so a wrong guess is corrected at once
// without the shape riding along every time.
func refusal(ctx context.Context, method, pattern string, resp APIResponse) error {
	text := fmt.Sprintf("HTTP %d: %s", resp.Status, clip(string(resp.Body), 1500))
	if resp.Shape != "" && changeGateFrom(ctx).firstShape(method+" "+pattern) {
		text += fmt.Sprintf("\nThe body %s %s takes (keys and JSON types): %s", method, pattern, resp.Shape)
	}
	return errors.New(text)
}

func bodyOrEmpty(body json.RawMessage) []byte {
	if len(body) == 0 || string(body) == "null" {
		return nil
	}
	return body
}

// ChangeToolName is the tool that changes the platform.
const ChangeToolName = "change_api"

// ChangeTool changes the platform through its API as the asking user. The
// answer's ChangeGate decides whether a change runs now or waits for the
// user; a change that waits answers so, and the loop then ends the answer.
func ChangeTool() Tool {
	return Tool{
		Name: ChangeToolName,
		Description: "Change the platform through one POST, PUT, PATCH or DELETE endpoint of its API, as the user (find it with search_api, whose results mark each route " +
			"[recoverable] or [irreversible]). Read and preview first with call_api so the change is right the first time. " +
			"Depending on the user's permission mode the change runs now and you get its answer, or it is held for the user's confirmation and you are told so; " +
			"never repeat a held change. Give `reason`: one sentence the user reads when confirming.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"method":{"type":"string","enum":["POST","PUT","PATCH","DELETE"]},` +
			`"path":{"type":"string","description":"e.g. /api/v1/deployments/12/replicas"},` +
			`"query":{"type":"object","description":"query parameters"},` +
			`"body":{"type":"object","description":"the JSON body"},` +
			`"reason":{"type":"string","description":"why, in one sentence, in the user's language"}},"required":["method","path","reason"]}`),
		Call: changeAPI,
	}
}

func changeAPI(ctx context.Context, env ToolEnv, args json.RawMessage) (string, error) {
	var a struct {
		Method string          `json:"method"`
		Path   string          `json:"path"`
		Query  map[string]any  `json:"query"`
		Body   json.RawMessage `json:"body"`
		Reason string          `json:"reason"`
	}
	if err := strictArgs(args, &a); err != nil {
		return "", err
	}
	method := strings.ToUpper(strings.TrimSpace(a.Method))
	switch method {
	case "POST", "PUT", "PATCH", "DELETE":
	default:
		return "", fmt.Errorf("method must be POST, PUT, PATCH or DELETE; read with call_api")
	}
	w, err := writerOf(env.API())
	if err != nil {
		return "", err
	}
	path, query, err := splitPathQuery(a.Path, a.Query)
	if err != nil {
		return "", err
	}
	pattern, effect, err := w.Classify(method, path, query)
	if err != nil {
		return "", err
	}
	gate := changeGateFrom(ctx)
	action := Action{Method: method, Path: withQuery(path, query), Body: bodyOrEmpty(a.Body), Effect: effect, Reason: strings.TrimSpace(a.Reason)}
	decision := gate.Mode().Decide(effect)
	if decision == DecisionRun && effect != EffectRead && gate.pendingCount() > 0 {
		// A change after one that waits for the user may depend on it: it
		// waits too, and they run in order once confirmed.
		decision = DecisionConfirm
	}
	switch decision {
	case DecisionRefuse:
		return "", fmt.Errorf("in this conversation you may not change anything; tell the user exactly what to change (%s %s) and where in the console", method, pattern)
	case DecisionConfirm:
		id, err := gate.hold(action)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("held for the user's confirmation as change #%d (%s %s, %s); it has not run. Do not call it again. "+
			"Propose any other change this task needs now, then end your answer: say briefly what the changes do and why. "+
			"Once the user confirms, you get their results and continue.", id, method, pattern, effect), nil
	}
	resp, err := w.Send(ctx, method, path, query, action.Body)
	if err != nil {
		return "", err
	}
	if resp.Status >= 400 {
		return "", refusal(ctx, method, pattern, resp)
	}
	return fmt.Sprintf("done (HTTP %d): %s", resp.Status, clip(redactedText(resp.Body), 3000)), nil
}

// RunAction makes a change the asker confirmed: classified again, refused
// when the route is kept from the assistant, never held - the asker has
// already decided. It answers what change_api would have answered.
func RunAction(ctx context.Context, api APIReader, a Action) (string, error) {
	w, err := writerOf(api)
	if err != nil {
		return "", err
	}
	path, rawQuery, _ := strings.Cut(a.Path, "?")
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", fmt.Errorf("query: %v", err)
	}
	pattern, _, err := w.Classify(a.Method, path, query)
	if err != nil {
		return "", err
	}
	resp, err := w.Send(ctx, a.Method, path, query, bodyOrEmpty(a.Body))
	if err != nil {
		return "", err
	}
	if resp.Status >= 400 {
		return "", refusal(ctx, a.Method, pattern, resp)
	}
	return fmt.Sprintf("done (HTTP %d): %s", resp.Status, clip(redactedText(resp.Body), 3000)), nil
}

func withQuery(path string, query url.Values) string {
	if len(query) == 0 {
		return path
	}
	return path + "?" + query.Encode()
}

// redactedText is a change's answer with its secrets removed, as reads are.
func redactedText(body []byte) string {
	var data any
	if json.Unmarshal(body, &data) != nil {
		return string(body)
	}
	out, err := json.Marshal(redact(data))
	if err != nil {
		return string(body)
	}
	return string(out)
}
