package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/pushstate"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// PushedStateDecl is what a module pushes as tables (Host.DeclarePushedState):
// the kinds, the feature keys its availability rows answer for, and the
// codes its notices use. It is all a module may push: a kind not in Tables
// is refused by PushState and WithdrawState (PLUGIN_STATE_NOT_PERMITTED),
// whatever its access for a plugin; see pushstate.Module for the rule.
type PushedStateDecl struct {
	// Tables are the table kinds it pushes (extapi.KindNodeHolds, ...).
	Tables []string
	// Features are the feature keys it answers for through availability
	// rows: gate self (it answers) or none (always full). They are not
	// declared again with DeclareFeatures.
	Features []extapi.FeatureDecl
	// Codes are the product codes (UPPER_SNAKE) its notices use, beside
	// the core's feature codes; each has console text like any other code.
	Codes []string
}

// ErrStateNotOpen is returned by PushState and WithdrawState before every
// module's Init has run: pushed state opens after them.
var ErrStateNotOpen = errors.New("pushed state opens once every module's Init has run")

// modulePusher is one module's in-process pushes: its declaration, and the
// generation it last used per kind. Its pushes are serial, so each takes
// the next generation and none is ever stale or superseded by its own.
type modulePusher struct {
	module pushstate.Module
	mu     sync.Mutex
	last   map[string]uint64
}

// DeclarePushedState declares what the module pushes as tables, once,
// during Init. A kind this build does not define, a feature key that is not
// valid or declared twice (here, by another module, or with
// DeclareFeatures), a gate other than self or none, or a second call is
// refused, and so is a call after Init (ErrHostClosed).
func (h *Host) DeclarePushedState(d PushedStateDecl) error {
	if h.reg.closed {
		return ErrHostClosed
	}
	if _, dup := h.reg.pushers[h.name]; dup {
		return fmt.Errorf("extension %s: pushed state is already declared", h.name)
	}
	m := pushstate.Module{Name: h.name, Tables: slices.Clone(d.Tables), Features: slices.Clone(d.Features), Codes: slices.Clone(d.Codes)}
	if err := m.Check(); err != nil {
		return fmt.Errorf("extension %s: %w", h.name, err)
	}
	for _, other := range h.reg.pushers {
		for _, f := range m.Features {
			if slices.ContainsFunc(other.module.Features, func(g extapi.FeatureDecl) bool { return g.Key == f.Key }) {
				return fmt.Errorf("extension %s: feature %s is already declared by %s", h.name, f.Key, other.module.Name)
			}
		}
	}
	if h.reg.pushers == nil {
		h.reg.pushers = map[string]*modulePusher{}
	}
	h.reg.pushers[h.name] = &modulePusher{module: m, last: map[string]uint64{}}
	return nil
}

// PushState pushes t, the module's whole table of its kind, and returns
// once the writer tick committed it: the same strict decoding, checks,
// merge with other owners' tables (the kind's rule), persistence and
// enforcement as a plugin package's push, as the owner named by the
// module (pushstate.Module). The table replaces what the module pushed of
// that kind before; pushes are serial per module. A refusal is a
// *messages.ProductError with the push's code (PLUGIN_STATE_NOT_PERMITTED,
// PLUGIN_STATE_NOT_OWNER, PLUGIN_STATE_REJECTED, PLUGIN_STATE_NOT_SAVED,
// ...). It may be called once every Init has run (ErrStateNotOpen before),
// from a Service, a route handler or any goroutine, never from inside a
// hook.
func (h *Host) PushState(ctx context.Context, t extapi.Table) (*extapi.StateAck, error) {
	mp, state, err := h.pusher()
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, fmt.Errorf("extension %s: PushState(nil)", h.name)
	}
	body, err := extapi.Marshal(t)
	if err != nil {
		return nil, fmt.Errorf("extension %s: encode the %s table: %w", h.name, t.TableKind(), err)
	}
	kind := t.TableKind()
	mp.mu.Lock()
	defer mp.mu.Unlock()
	gen := mp.last[kind]
	for _, held := range state.Held(h.name) {
		if held.Kind == kind {
			gen = max(gen, held.Generation)
		}
	}
	gen++
	mp.last[kind] = gen
	ack, werr := state.Push(ctx, mp.module.Pusher(), &extapi.StatePush{Kind: kind, Schema: t.TableSchema(), Generation: gen, Body: body})
	if werr != nil {
		return nil, messages.NewProductError(werr.Code, werr.Message, map[string]any(werr.Params))
	}
	return ack, nil
}

// WithdrawState removes the module's table of kind, as if it had never
// pushed it, in one commit (pushstate.State.Withdraw): its rows stop
// counting, its holds are released in one pass, and an administrator's
// overrides of it go with it. Withdrawing a table the module does not hold
// succeeds. Like PushState, it may be called once every Init has run.
func (h *Host) WithdrawState(ctx context.Context, kind string) error {
	mp, state, err := h.pusher()
	if err != nil {
		return err
	}
	mp.mu.Lock()
	defer mp.mu.Unlock()
	return state.Withdraw(ctx, mp.module.Pusher(), kind)
}

func (h *Host) pusher() (*modulePusher, *pushstate.State, error) {
	state := h.reg.state.Load()
	if state == nil {
		return nil, nil, ErrStateNotOpen
	}
	mp := h.reg.pushers[h.name]
	if mp == nil {
		return nil, nil, fmt.Errorf("extension %s: pushes state without DeclarePushedState", h.name)
	}
	return mp, state, nil
}

// pushingModules are the modules that declared pushed state, by name, for
// pushed state's configuration. A feature key one declares that a module
// also declared with DeclareFeatures is refused: it would have two owners.
func (set *extensionSet) pushingModules() ([]pushstate.Module, error) {
	var out []pushstate.Module
	for _, name := range slices.Sorted(maps.Keys(set.pushers)) {
		m := set.pushers[name].module
		for _, f := range m.Features {
			if by, static := set.featureBy[featuregate.Key(f.Key)]; static {
				return nil, fmt.Errorf("extension %s: feature %s is declared by %s with DeclareFeatures too", name, f.Key, by)
			}
		}
		out = append(out, m)
	}
	return out, nil
}
