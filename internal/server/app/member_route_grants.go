//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// memberRouteGrantPatience is how long the admission of a member connection
// waits for a fresh grant when the list this member last confirmed is older
// than the proof window but still within the limit its own admission is
// carried to, and names the peer: then the list answers. Half the route
// probe's timeout, so the probe of a new connection is answered within it
// whatever the storage under this member does (ADR 0106 decision 6). A grant
// in flight longer than this is not waited for again.
const memberRouteGrantPatience = memberReachTimeout / 2

// memberRouteGrants takes the grants that admit connections between members,
// one at a time: the connections that need an admission while a grant is in
// flight share its answer instead of queueing a replicated write each. A
// grant runs to its own timeout whoever waits for it, so a caller that gives
// up (a probe that timed out, a client gone) does not throw away a write the
// next connection needs.
type memberRouteGrants struct {
	grant func(context.Context) ([]store.ClusterTransportMember, error)

	mu     sync.Mutex
	flight *memberRouteGrantFlight
}

// memberRouteGrantFlight is one grant; members and err are set before done
// closes.
type memberRouteGrantFlight struct {
	started time.Time
	done    chan struct{}
	members []store.ClusterTransportMember
	err     error
}

func newMemberRouteGrants(grant func(context.Context) ([]store.ClusterTransportMember, error)) *memberRouteGrants {
	return &memberRouteGrants{grant: grant}
}

// join returns the grant in flight, and starts one when none is. The grant
// keeps ctx's values but not its cancellation, and ends at the grant timeout.
func (g *memberRouteGrants) join(ctx context.Context) *memberRouteGrantFlight {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.flight != nil {
		return g.flight
	}
	flight := &memberRouteGrantFlight{started: time.Now(), done: make(chan struct{})}
	g.flight = flight
	go func() {
		bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), store.ClusterMembershipGrantTimeout)
		defer cancel()
		flight.members, flight.err = g.grant(bounded)
		g.mu.Lock()
		g.flight = nil
		g.mu.Unlock()
		close(flight.done)
	}()
	return flight
}

// memberRouteKey picks a member key for one connection between members. It answers from
// the membership this process last confirmed, so that opening a connection
// does not wait for a replicated write:
//   - a list no older than the proof window that names the member answers;
//   - a list older than that but within the limit this member's own
//     admission is carried to on renewals that get no answer (ADR 0109
//     decision 11), and that names the member, answers unless a grant
//     answers within memberRouteGrantPatience: its refusal still refuses,
//     and its list decides;
//   - otherwise a grant decides: a member admitted since the last
//     confirmation is found that way, and one removed since then is still
//     accepted until the next confirmation.
//
// A grant that brings no answer (storage stalled, no leader) is not a
// refusal: the older list then stands in for it, as it does when the grant
// is slower than the patience. Either way the list is one this member's own
// admission still stands on: a close of that admission forgets it.
func (g *memberRouteGrants) memberRouteKey(ctx context.Context, confirmed func(time.Duration) ([]store.ClusterTransportMember, bool), pick func([]store.ClusterTransportMember) string) (string, error) {
	if members, ok := confirmed(memberRouteMembershipAge()); ok {
		if key := pick(members); key != "" {
			return key, nil
		}
	}
	aged := func() string {
		if members, ok := confirmed(memberRouteUnansweredAge()); ok {
			return pick(members)
		}
		return ""
	}
	called := time.Now()
	flight := g.join(ctx)
	if aged() == "" {
		members, err := flight.wait(ctx)
		if err == nil && pick(members) == "" && flight.started.Before(called) {
			// A grant that started before this call may predate the
			// peer's admission: one that starts after it decides.
			members, err = g.join(ctx).wait(ctx)
		}
		if err != nil {
			return "", err
		}
		return pick(members), nil
	}
	patience := time.NewTimer(time.Until(flight.started.Add(memberRouteGrantPatience)))
	defer patience.Stop()
	select {
	case <-flight.done:
	case <-patience.C:
		return g.standIn(ctx, flight, aged(), pick)
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.Canceled) {
			// The caller's own cancellation is not a missing answer.
			return "", ctx.Err()
		}
		return g.standIn(ctx, flight, aged(), pick)
	}
	if flight.err != nil {
		if store.GrantUndecided.Unanswered(flight.err) {
			return g.standIn(ctx, flight, aged(), pick)
		}
		return "", flight.err
	}
	return pick(flight.members), nil
}

// wait is the flight's answer, or ctx's end.
func (f *memberRouteGrantFlight) wait(ctx context.Context) ([]store.ClusterTransportMember, error) {
	select {
	case <-f.done:
		return f.members, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// standIn is the answer when the list stands in for a grant that brought no
// answer in time. The list is read again after the wait: one this member's
// admission dropped meanwhile no longer answers, and then the grant's own
// error, or the caller's, is the answer.
func (g *memberRouteGrants) standIn(ctx context.Context, flight *memberRouteGrantFlight, key string, pick func([]store.ClusterTransportMember) string) (string, error) {
	if key != "" {
		return key, nil
	}
	select {
	case <-flight.done:
		if flight.err != nil {
			return "", flight.err
		}
		return pick(flight.members), nil
	default:
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "", context.DeadlineExceeded
}
