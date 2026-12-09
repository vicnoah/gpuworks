//go:build linux && dqlite

package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster"
)

// statusProgressRead asks the database node at address, which must be member
// id, for its own Raft progress over the member transport. Tests replace it.
var statusProgressRead = func(ctx context.Context, config *tls.Config, address string, id uint64) (cluster.RaftProgress, error) {
	return cluster.ReadRaftProgress(ctx, address, id, statusDatabaseDial(config, address))
}

// statusProgress is one member's answer to the Raft progress question
// (docs/adr/0109-member-serving-state.md decision 16): the node's own values
// and when the answer arrived, or why there is none. An unknown progress is
// never shown as zero.
type statusProgress struct {
	known      bool
	progress   cluster.RaftProgress
	observedAt time.Time
	// unknown says why the member's progress is not known, and detail
	// words it for the report.
	unknown ClusterRaftProgressUnknown
	detail  string
}

// observeRaftProgress asks this member and every member whose database port
// probed open for its own Raft progress, all at once, so that a member that
// does not answer adds one deadline to the observation, not one per member.
// It reads the membership the report already holds.
func (s *clusterStatus) observeRaftProgress(ctx context.Context, cfg Config, timeout time.Duration) {
	databases := make(map[uint64]string, len(s.peers)+1)
	for _, peer := range s.peers {
		databases[peer.id] = peer.database
	}
	databases[s.id] = localListener(s.database)
	transport, transportErr := statusDatabaseTLS(cfg, *s)
	answers := make([]statusProgress, len(s.members))
	var wg sync.WaitGroup
	for i, member := range s.members {
		database, ok := databases[member.id]
		if !ok {
			database = "not observed"
		}
		switch {
		case member.address == "":
			answers[i] = statusProgress{unknown: ClusterRaftProgressUnknown{Reason: ClusterProgressNotAsked}, detail: "no database address"}
		case database != "open":
			answers[i] = statusProgress{unknown: ClusterRaftProgressUnknown{Reason: ClusterProgressNotAsked}, detail: "database " + database}
		case transportErr != nil:
			answers[i] = statusProgress{unknown: ClusterRaftProgressUnknown{Reason: ClusterProgressNoTransport}, detail: transportErr.Error()}
		default:
			wg.Add(1)
			go func() {
				defer wg.Done()
				answers[i] = askStatusProgress(ctx, transport, member.address, member.id, timeout)
			}()
		}
	}
	wg.Wait()
	s.progress = make(map[uint64]statusProgress, len(s.members))
	for i, member := range s.members {
		s.progress[member.id] = answers[i]
	}
}

func askStatusProgress(ctx context.Context, transport *tls.Config, address string, id uint64, timeout time.Duration) statusProgress {
	// A caller that has already given up gets "not asked", not a timeout
	// that no member caused.
	if err := ctx.Err(); err != nil {
		return statusProgress{unknown: ClusterRaftProgressUnknown{Reason: ClusterProgressNotAsked}, detail: err.Error()}
	}
	// The question is bounded by the probe timeout, the cluster package's
	// own limit and the caller's deadline, whichever is shortest; that is
	// the bound a timeout reports.
	within := min(timeout, cluster.ClusterQuestionLimit)
	if deadline, ok := ctx.Deadline(); ok {
		within = min(within, time.Until(deadline).Round(time.Millisecond))
	}
	callCtx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	progress, err := statusProgressRead(callCtx, transport, address, id)
	observedAt := time.Now().UTC()
	if err == nil {
		return statusProgress{known: true, progress: progress, observedAt: observedAt}
	}
	var failure *cluster.NodeFailure
	var unusable *cluster.RaftProgressUnusable
	var netErr net.Error
	switch {
	case errors.As(err, &failure):
		// A database process that predates the question answers with the
		// failure for an unknown cluster format.
		return statusProgress{unknown: ClusterRaftProgressUnknown{Reason: ClusterProgressRefused, NodeCode: failure.Code},
			detail: fmt.Sprintf("code %d %s", failure.Code, failure.Message)}
	case errors.As(err, &unusable):
		return statusProgress{unknown: ClusterRaftProgressUnknown{Reason: ClusterProgressUnusable}, detail: unusable.Detail}
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()):
		return statusProgress{unknown: ClusterRaftProgressUnknown{Reason: ClusterProgressTimeout, Within: within},
			detail: fmt.Sprintf("no answer within %s", within)}
	default:
		return statusProgress{unknown: ClusterRaftProgressUnknown{Reason: ClusterProgressNoAnswer}, detail: strings.ReplaceAll(err.Error(), "\n", "; ")}
	}
}

func (s clusterStatus) formatRaftProgress(b *strings.Builder) {
	fmt.Fprintln(b, "Raft progress:")
	for _, member := range s.members {
		p, ok := s.progress[member.id]
		if !ok {
			p = statusProgress{unknown: ClusterRaftProgressUnknown{Reason: ClusterProgressNotAsked}, detail: "not observed"}
		}
		if !p.known {
			fmt.Fprintf(b, "  %d %s unknown (%s: %s)\n", member.id, member.address, p.unknown.Reason, p.detail)
			continue
		}
		leader := "none"
		if p.progress.Leader != 0 {
			leader = fmt.Sprint(p.progress.Leader)
		}
		fmt.Fprintf(b, "  %d %s applied=%d stored=%d commit=%d term=%d state=%s leader=%s observed_at=%s\n",
			member.id, member.address, p.progress.Applied, p.progress.Stored, p.progress.Commit, p.progress.Term,
			p.progress.State, leader, p.observedAt.UTC().Format("2006-01-02T15:04:05.000Z07:00"))
	}
}
