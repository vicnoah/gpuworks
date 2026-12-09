//go:build linux && dqlite

package app

import (
	"context"
	"log/slog"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster"
)

// nodeLossPoll is how often an observation of the role in flight reads this
// member's database node verdict, so that a node that steps down while the
// observation waits on the database ends the term without waiting out the
// observation timeout. The verdict is an in-memory read.
const nodeLossPoll = 100 * time.Millisecond

// nodeLossEndsTerm is observe answered "not this member" while this member's
// own database node has lost its leader as readyz judges it (ADR 0109
// decisions 2 and 14): it stepped down for want of a majority's contact, or
// has known no leader for longer than hold. The verdict is read before the
// observation and every nodeLossPoll while it is in flight; an observation
// cut short this way is cancelled and not waited for (it returns on its own
// context). A store without a node of its own always knows a leader, so the
// verdict never answers for it.
func nodeLossEndsTerm(node func() cluster.NodeLeader, hold time.Duration, now func() time.Time, observe func(context.Context) (bool, error)) func(context.Context) (bool, error) {
	lost := func() bool { return node().Lost(now(), hold) }
	return func(ctx context.Context) (bool, error) {
		if lost() {
			return false, nil
		}
		type answer struct {
			local bool
			err   error
		}
		observation, cancel := context.WithCancel(ctx)
		answered := make(chan answer, 1)
		go func() {
			local, err := observe(observation)
			answered <- answer{local, err}
		}()
		poll := time.NewTicker(nodeLossPoll)
		defer poll.Stop()
		for {
			select {
			case a := <-answered:
				cancel()
				if lost() {
					return false, nil
				}
				return a.local, a.err
			case <-poll.C:
				if lost() {
					cancel()
					return false, nil
				}
			}
		}
	}
}

// logNodeLoss says why a leader term ended when this member's database node
// knows no leader at now; the supervisor calls it only when a term, or a
// role an earlier supervisor held, has ended, so a follower or a starting
// process whose node knows no leader logs nothing here (readyz logs that).
func logNodeLoss(log *slog.Logger, n cluster.NodeLeader, now time.Time, hold time.Duration) {
	if log == nil || !n.Lost(now, hold) {
		return
	}
	log.Info("the leader term ended: this member's database node knows no leader",
		"no_majority_contact", n.NoMajority, "without_leader_ms", now.Sub(n.Since).Milliseconds(), "hold_ms", hold.Milliseconds())
}
