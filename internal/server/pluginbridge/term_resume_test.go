package pluginbridge

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/pluginhost"
	"gpuworks.ai/gpuworks/internal/server/store/pstate"
	"gpuworks.ai/gpuworks/pkg/extapi"
)

// heldAtSpawn records, when the plugin host asks for a plugin process, what
// pushed state holds for that plugin; it starts nothing.
type heldAtSpawn struct {
	mu     sync.Mutex
	bridge *Bridge
	held   [][]extapi.HeldState
}

func (h *heldAtSpawn) Spawn(_ context.Context, req pluginhost.SpawnRequest) (pluginhost.Process, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.held = append(h.held, h.bridge.State().Held(req.Spec.ID))
	return nil, errors.New("this test starts no process")
}

func (h *heldAtSpawn) first() ([]extapi.HeldState, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.held) == 0 {
		return nil, false
	}
	return h.held[0], true
}

// A member's business opens the bridge, and pushed state with it, long
// before the member leads: when its term begins, pushed state reads the
// store again before any plugin starts, so a plugin's handshake is handed
// what the earlier leaders committed, not the snapshot of the member's
// start (GWKS-1005).
//
//	go test ./internal/server/pluginbridge -count=1 -run '^TestATermReadsPushedStateBeforeItStartsAPlugin$'
func TestATermReadsPushedStateBeforeItStartsAPlugin(t *testing.T) {
	w := newWorld(t, nil)
	b := w.open()
	install(t, b, w.pkg("acme_backup", "1.0.0", nil), true)

	// The other member's business starts now.
	sp := &heldAtSpawn{}
	later := w.openStopped(sp)
	sp.bridge = later

	// The leader commits a table of the plugin's after that.
	table := pstate.TableWrite{Record: pstate.Owner{Owner: "acme_backup", Kind: extapi.KindNodeHolds, Schema: 1, Generation: 5, Digest: "sha256:x"}}
	table.Insert.NodeHolds = []pstate.NodeHold{{Owner: "acme_backup", NodeID: 3, Code: "ACME_MAINTENANCE"}}
	if _, err := w.st.WritePushedState(context.Background(), &pstate.Batch{Tables: []pstate.TableWrite{table}}); err != nil {
		t.Fatal(err)
	}

	// The other member leads.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- later.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(10 * time.Second)
	for {
		held, ok := sp.first()
		if ok {
			if len(held) != 1 || held[0].Kind != extapi.KindNodeHolds || held[0].Generation != 5 {
				t.Fatalf("pushed state held for the plugin as it started = %+v, want node_holds at generation 5", held)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the plugin was never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
