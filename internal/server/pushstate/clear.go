package pushstate

import (
	"context"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store/pstate"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// NotARestriction refuses clearing a table of kind, which is not a
// restriction: clearing a grant would take away what its owner granted
// rather than release what it restricted, so only an owner's own push or
// its uninstall removes one.
func NotARestriction(owner, kind string) *messages.ProductError {
	return messages.NewProductError(messages.ErrorBadRequest, "only a restriction table ("+restrictKindList()+") can be cleared, not "+kind,
		map[string]any{"plugin": owner, "kind": kind})
}

func restrictKindList() string {
	var out string
	for _, k := range kindList {
		if k.class != extapi.Restrict {
			continue
		}
		if out != "" {
			out += ", "
		}
		out += k.name
	}
	return out
}

// restricts reports whether kind is a restriction this build defines.
func restricts(kind string) bool {
	k := kindNamed(kind)
	return k != nil && k.class == extapi.Restrict
}

// ClearTable removes owner's table of kind, a restriction, and every
// override of it, in one commit, as if the owner had never pushed it: the
// holds it set are released in one pass of the scheduling holds, and the
// owner's next push of the kind starts a fresh table at any generation.
// It is the offline `gpuworks plugin pstate clear`, applied at boot from
// the maintenance journal before any plugin starts. Clearing a table that
// is not there commits nothing new and succeeds, so applying the journal
// twice is harmless. A grant kind is refused with NotARestriction; a
// persistence failure is returned as it is and changes nothing.
func (s *State) ClearTable(ctx context.Context, owner, kind string) error {
	if !restricts(kind) {
		return NotARestriction(owner, kind)
	}
	return s.clearOp(ctx, owner, kind)
}

// clearOp removes owner's tables of kinds and their overrides in one
// commit.
func (s *State) clearOp(ctx context.Context, owner string, kinds ...string) error {
	return s.enqueue(ctx, s.clearingOp(owner, kinds))
}

// clearingOp is the op that removes owner's tables of kinds and their
// overrides.
func (s *State) clearingOp(owner string, kinds []string) *op {
	o := &op{build: func(*pstate.Batch) error { return nil }}
	if len(kinds) == 1 {
		o.kind = kinds[0]
	}
	for _, kind := range kinds {
		o.clear = append(o.clear, pstate.OwnerKind{Owner: owner, Kind: kind})
	}
	o.after = func(_ pstate.Result, err error) {
		if err != nil {
			return
		}
		for _, kind := range kinds {
			delete(s.parts, ownerKind{owner, kind})
			for id, ov := range s.overrides {
				if ov.Owner == owner && ov.Kind == kind {
					delete(s.overrides, id)
				}
			}
			for id, so := range s.superseded {
				if so.o.Owner == owner && so.o.Kind == kind {
					delete(s.superseded, id)
				}
			}
		}
	}
	return o
}
