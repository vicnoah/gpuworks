package aihelper

import (
	"encoding/json"
	"fmt"
	"sync"
)

// Effect is what a request to the platform API does to it (docs/adr/0133):
// the api package classifies every route, and a platform token's scope, the
// assistant's permission mode and MCP's tools are all decided by it.
type Effect string

const (
	// EffectRead changes nothing: a GET, or a preview such as /evaluate or
	// an edit with ?dry_run=1.
	EffectRead Effect = "read"
	// EffectRecoverable changes state that a later request puts back as it
	// was, losing no data, costing no money and weakening no security:
	// start, stop, scale, edit or create a deployment, download a model.
	EffectRecoverable Effect = "recoverable"
	// EffectIrreversible is every other change: deleting, uninstalling,
	// upgrading, renting or releasing machines, credentials, security and
	// anything that sends data outside.
	EffectIrreversible Effect = "irreversible"
)

// Valid reports whether e is one of the three effects.
func (e Effect) Valid() bool {
	return e == EffectRead || e == EffectRecoverable || e == EffectIrreversible
}

// Mode is how far the asker lets the assistant change the platform on its
// own. Whatever the mode, a change runs as the asker, with their role.
type Mode string

const (
	// ModeReadOnly offers no tool that changes anything; previews still run.
	ModeReadOnly Mode = "read_only"
	// ModeConfirm runs previews and waits for the asker on every change.
	ModeConfirm Mode = "confirm"
	// ModeAutoRecoverable runs recoverable changes at once and waits for the
	// asker on irreversible ones.
	ModeAutoRecoverable Mode = "auto_recoverable"
	// ModeAutoAll runs every change at once.
	ModeAutoAll Mode = "auto_all"
)

// Modes are the permission modes in the order the console offers them.
var Modes = []Mode{ModeReadOnly, ModeConfirm, ModeAutoRecoverable, ModeAutoAll}

// DefaultConsoleMode is the mode the console starts in; an API caller that
// names none gets ModeReadOnly, as before modes existed.
const DefaultConsoleMode = ModeConfirm

// ParseMode reads a mode; "" is ModeReadOnly.
func ParseMode(s string) (Mode, bool) {
	if s == "" {
		return ModeReadOnly, true
	}
	for _, m := range Modes {
		if string(m) == s {
			return m, true
		}
	}
	return "", false
}

// Decision is what a mode does with a change of some effect.
type Decision int

const (
	// DecisionRun runs the change now.
	DecisionRun Decision = iota
	// DecisionConfirm holds the change until the asker confirms it.
	DecisionConfirm
	// DecisionRefuse never runs it.
	DecisionRefuse
)

// Decide is what m does with a change of effect e.
func (m Mode) Decide(e Effect) Decision {
	switch {
	case e == EffectRead:
		return DecisionRun
	case m == ModeAutoAll:
		return DecisionRun
	case m == ModeAutoRecoverable && e == EffectRecoverable:
		return DecisionRun
	case m == ModeConfirm || m == ModeAutoRecoverable:
		return DecisionConfirm
	default:
		return DecisionRefuse
	}
}

// Action is one change to the platform API: what the model asked for, the
// effect the server classified it as, and the model's reason, shown to the
// asker when it waits for them.
type Action struct {
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Body   json.RawMessage `json:"body,omitempty"`
	Effect Effect          `json:"effect"`
	Reason string          `json:"reason,omitempty"`
}

// maxPendingActions bounds the changes one answer may leave for the asker:
// one card the asker can read in one go.
const maxPendingActions = 5

// ChangeGate decides, for one answer, whether each change the model asks
// for runs now or waits for the asker, and keeps those that wait. It is
// safe for the concurrent tool calls of one round.
type ChangeGate struct {
	mode Mode
	// onQueue, when set, hears each change as it is held.
	onQueue func(id int, a Action)

	mu      sync.Mutex
	pending []Action
	// shapes are the routes whose body shape the model has been shown.
	shapes map[string]bool
}

// NewChangeGate is the gate of one answer in mode; an unknown or empty mode
// is read-only.
func NewChangeGate(mode Mode) *ChangeGate { return &ChangeGate{mode: mode.orReadOnly()} }

func (m Mode) orReadOnly() Mode {
	if _, ok := permissionPrompts[m]; ok {
		return m
	}
	return ModeReadOnly
}

// Mode is the gate's permission mode.
func (g *ChangeGate) Mode() Mode {
	if g == nil {
		return ModeReadOnly
	}
	return g.mode
}

// hold keeps a for the asker and answers its id, or an error once the
// answer holds as many as one card shows.
func (g *ChangeGate) hold(a Action) (int, error) {
	g.mu.Lock()
	if len(g.pending) >= maxPendingActions {
		g.mu.Unlock()
		return 0, fmt.Errorf("%d changes already wait for the user's confirmation in this answer; propose the rest after they are confirmed", maxPendingActions)
	}
	g.pending = append(g.pending, a)
	id := len(g.pending)
	g.mu.Unlock()
	if g.onQueue != nil {
		g.onQueue(id, a)
	}
	return id, nil
}

// Pending is the changes held for the asker, in the order the model asked.
func (g *ChangeGate) Pending() []Action {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]Action(nil), g.pending...)
}

func (g *ChangeGate) pendingCount() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.pending)
}

// permissionPrompts tell the model, per mode, what it may change and how to
// go about it. In the modes that ask the user, the model is steered to read
// and preview first and to propose everything a task needs at once, so the
// user confirms one card instead of being asked again and again.
var permissionPrompts = map[Mode]string{
	ModeReadOnly: `

Permission mode: read only. You cannot change anything; previews (call_api with a method, such as POST /api/v1/evaluate or ?dry_run=1) still run. ` +
		`When a change is needed, say exactly what to change - the endpoint and body, or where in the console - and why.`,
	ModeConfirm: `

Permission mode: every change needs the user's confirmation. Reads and previews run at once. Work like this: read what you need and preview the change ` +
		`(POST /api/v1/evaluate, PUT /api/v1/deployments/{id} with dry_run=1) so it is right the first time; then call change_api for every change the task needs, ` +
		`in the order they must run, in one turn - they go to the user on one card and run in that order once confirmed. Do not ask for permission in your text, ` +
		`do not propose one change, wait, then the next when you already know it, and do not hold a change you are unsure of: preview it first. ` +
		`After the user confirms you get each result and continue; if the user does not confirm, do not propose the same change again unless asked.`,
	ModeAutoRecoverable: `

Permission mode: recoverable changes run at once (start, stop, scale, edit or create a deployment, download a model ...); irreversible ones ` +
		`(deleting, uninstalling, upgrading, renting or releasing machines ...) wait for the user's confirmation. Preview before changing. ` +
		`Make the recoverable changes yourself and check that they took effect; propose all the irreversible ones the task needs together, at the end, and say why.`,
	ModeAutoAll: `

Permission mode: every change runs at once, irreversible ones included - you act for the user. Preview before changing, change only what the task needs, ` +
		`never delete or release anything the user did not ask about, and check that each change took effect.`,
}

// WithPermissionMode adds what the mode lets the assistant change to a
// landing's system prompt.
func WithPermissionMode(system string, mode Mode) string {
	return system + permissionPrompts[mode.orReadOnly()]
}

// firstShape reports whether route's body shape is yet to be shown in this
// answer, and marks it shown. Without a gate it is always shown.
func (g *ChangeGate) firstShape(route string) bool {
	if g == nil {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.shapes[route] {
		return false
	}
	if g.shapes == nil {
		g.shapes = map[string]bool{}
	}
	g.shapes[route] = true
	return true
}
