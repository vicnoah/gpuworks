package hub

import (
	"context"
	"errors"
	"time"

	"gpuworks.ai/gpuworks/internal/agentconf"
	"gpuworks.ai/gpuworks/internal/server/recovery"
	"gpuworks.ai/gpuworks/internal/server/store"
)

type serverDialReconnectAttempt struct {
	done  chan struct{}
	err   error
	reset bool
}

// ReconnectServerDial bypasses backoff for an operator's request, joining an
// existing attempt for this node instead of replacing its session twice.
func (h *Hub) ReconnectServerDial(ctx context.Context, uuid string) error {
	node, err := h.store.NodeByUUID(uuid)
	if err != nil {
		return err
	}
	if node.ConnectMode != agentconf.ServerDial || node.ServerDialAddress == "" {
		return errors.New("node has no server_dial endpoint")
	}
	return h.reconnectServerDialNode(ctx, node, true)
}

func (h *Hub) reconnectServerDialNode(ctx context.Context, node *store.Node, force bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.reconnectMu.Lock()
	if attempt := h.reconnectAttempts[node.UUID]; attempt != nil {
		h.reconnectMu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-attempt.done:
			return attempt.err
		}
	}
	if h.Online(node.UUID) {
		delete(h.reconnect, node.UUID)
		h.reconnectMu.Unlock()
		return nil
	}
	state := h.reconnect[node.UUID]
	if !force && !state.next.IsZero() && time.Now().Before(state.next) {
		h.reconnectMu.Unlock()
		return nil
	}
	secret, ok := node.PlaintextToken()
	if !ok {
		h.reconnectMu.Unlock()
		h.log.Warn("server_dial reconnect skipped: plaintext token unavailable", "node", node.UUID, "state", node.State)
		return errors.New("server_dial reconnect requires a recoverable node token")
	}
	attempt := &serverDialReconnectAttempt{done: make(chan struct{})}
	if h.reconnectAttempts == nil {
		h.reconnectAttempts = make(map[string]*serverDialReconnectAttempt)
	}
	h.reconnectAttempts[node.UUID] = attempt
	h.reconnectMu.Unlock()

	err := h.dialAgentWithSecret(ctx, node.ServerDialAddress, secret, 5*time.Second)
	if err != nil && ctx.Err() != nil {
		err = ctx.Err()
	}

	h.reconnectMu.Lock()
	if !attempt.reset {
		if err == nil {
			delete(h.reconnect, node.UUID)
		} else {
			state.failures++
			state.next = time.Now().Add(serverDialReconnectDelay(state.failures))
			h.reconnect[node.UUID] = state
		}
	}
	attempt.err = err
	delete(h.reconnectAttempts, node.UUID)
	close(attempt.done)
	h.reconnectMu.Unlock()
	if err != nil {
		h.log.Debug("server_dial reconnect failed", "node", node.UUID, "addr", node.ServerDialAddress, "err", err)
	} else {
		h.log.Info("server_dial reconnected", "node", node.UUID, "addr", node.ServerDialAddress)
	}
	return err
}

// RunServerDialReconnect redials registered reverse-connect nodes after server
// restarts and transient disconnects. Registered nodes authenticate with their
// stored per-node token. It runs for one leadership term and starts each with
// no backoff: what an earlier term, or this member's dials while another
// led, built up is not this term's, so a new leader dials every node at once.
//
// nodes lists the nodes to redial: the leadership term's view of the store
// (store.WithTermContext), so the term's reads end with it. A session a
// redial opens is this member's, as one an agent opens is, and records
// itself through the hub's store.
func (h *Hub) RunServerDialReconnect(ctx context.Context, interval time.Duration, nodes ServerDialNodes) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	h.reconnectMu.Lock()
	h.reconnect = map[string]reconnectState{}
	h.reconnectMu.Unlock()
	h.reconnectServerDialFrom(ctx, nodes)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.reconnectServerDialFrom(ctx, nodes)
		}
	}
}

// ServerDialNodes lists the registered nodes that listen for server_dial
// (store.Store.ServerDialNodesContext).
type ServerDialNodes func(ctx context.Context) ([]store.Node, error)

// reconnectServerDial is one pass over the nodes the hub's store lists.
func (h *Hub) reconnectServerDial(ctx context.Context) {
	h.reconnectServerDialFrom(ctx, h.store.ServerDialNodesContext)
}

func (h *Hub) reconnectServerDialFrom(ctx context.Context, list ServerDialNodes) {
	// The owner's context bounds discovery: a member that lost database
	// quorum must still stop this loop when its business generation ends.
	nodes, err := list(ctx)
	if err != nil {
		h.log.Warn("list server_dial nodes failed", "err", err)
		return
	}
	for i := range nodes {
		_ = h.reconnectServerDialNode(ctx, &nodes[i], false)
	}
}

func serverDialReconnectDelay(failures int) time.Duration {
	return recovery.Backoff(failures, 10*time.Second, 3, 5*time.Minute)
}

// ResetServerDialBackoff forgets a node's failed redials, so the next round
// dials it at once: recovery found the provider moved its agent.
func (h *Hub) ResetServerDialBackoff(uuid string) {
	h.reconnectMu.Lock()
	delete(h.reconnect, uuid)
	if attempt := h.reconnectAttempts[uuid]; attempt != nil {
		attempt.reset = true
	}
	h.reconnectMu.Unlock()
}

// ServerDialRecoveryReady lets the SSH recovery layer wait until the cheaper
// reverse-dial path has reached its maximum backoff tier.
func (h *Hub) ServerDialRecoveryReady(uuid string) bool {
	h.reconnectMu.Lock()
	defer h.reconnectMu.Unlock()
	state, ok := h.reconnect[uuid]
	return ok && serverDialReconnectDelay(state.failures) >= 5*time.Minute
}
