package app

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// nodeForgetBuffer is the subscription's buffer: a chunk of deleted nodes
// fits in it, and what overflows is coalesced by the bus, one event per node.
const nodeForgetBuffer = store.NodeReapChunk * 2

// nodeForgetRetry is how long after a failed read the nodes it was for are
// read again, when no fleet change wakes the loop first.
const nodeForgetRetry = 5 * time.Second

// nodeIDReader is what forgetting deleted nodes reads: which of the nodes
// it heard of are still there (store.Store.ExistingNodeIDs).
type nodeIDReader interface {
	ExistingNodeIDs(ctx context.Context, ids []uint) (map[uint]bool, error)
}

// forgetDeletedNodes drops what this member keeps in memory of the nodes
// that are deleted, whoever deleted them (a handler, a sweep, a create's
// rollback): forgetting is the deletion's subscribers' work, never its
// callers' (ADR 0138 decision 6). It follows store.NodeFleetTopic, read with
// store.NodeFleetChangeOf, coalesced: each wake takes every event waiting,
// reads once which of their nodes are still there, and hands the ids of the
// others to each of forget in one call. It goes by what the read says, not
// by the events' kinds: the bus keeps only a node's latest event for a
// subscriber that falls behind, and a status report racing the deletion may
// be announced after it. Node ids are never used again, so a node found
// gone stays gone. A failed read forgets nothing and is retried after
// nodeForgetRetry, or sooner with the next wake's nodes.
func forgetDeletedNodes(ctx context.Context, b *bus.Bus, nodes nodeIDReader, log *slog.Logger, forget ...func(ids []uint)) {
	if b == nil {
		return
	}
	sub := b.Subscribe(nodeForgetBuffer, store.NodeFleetTopic)
	defer sub.Close()
	forgetFrom(ctx, sub, nodes, log, nodeForgetRetry, forget...)
}

// forgetFrom is forgetDeletedNodes over the subscription sub, until ctx
// ends, reading again retryAfter a failed read.
func forgetFrom(ctx context.Context, sub *bus.Subscription, nodes nodeIDReader, log *slog.Logger, retryAfter time.Duration, forget ...func(ids []uint)) {
	heard := map[uint]bool{}
	take := func(ev bus.Event) {
		if c, ok := store.NodeFleetChangeOf(ev); ok {
			heard[c.NodeID] = true
		}
	}
	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-sub.C():
			take(ev)
		case <-retry:
		}
		retry = nil
	drain:
		for {
			select {
			case ev := <-sub.C():
				take(ev)
			default:
				break drain
			}
		}
		ids := make([]uint, 0, len(heard))
		for id := range heard {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		still, err := nodes.ExistingNodeIDs(ctx, ids)
		if err != nil {
			if ctx.Err() == nil && log != nil {
				log.Warn("could not read which nodes were deleted; read again shortly", "nodes", len(ids), "retry_in", retryAfter, "err", err)
			}
			retry = time.After(retryAfter)
			continue
		}
		var gone []uint
		for _, id := range ids {
			if !still[id] {
				gone = append(gone, id)
			}
		}
		clear(heard)
		if len(gone) == 0 {
			continue
		}
		for _, f := range forget {
			f(gone)
		}
	}
}
