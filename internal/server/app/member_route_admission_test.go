//go:build linux && dqlite

package app

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// GWKS-913: the leader's storage stalls while its own admission stays open on
// renewals that get no answer (ADR 0109 decision 11), so the member list it
// last confirmed grows older than the proof window. Every new connection a
// follower opens to it then needs an admission, and a fresh grant is a
// replicated write queued behind the stalled ones. The follower's probe must
// not wait for that write: the leader admits its members from the list its
// own admission still stands on, the follower stays ready, and business
// through it keeps reaching the leader. The connections opened meanwhile
// share one grant instead of queueing one write each.
func TestLeaderAdmitsItsMembersFromItsListWhileItsGrantStalls(t *testing.T) {
	stall := make(chan struct{})
	var grants, admissions atomic.Int32
	members := []store.ClusterTransportMember{{ID: 1, KeyFingerprint: "member-1"}, {ID: 2, KeyFingerprint: "member-2"}, {ID: 3, KeyFingerprint: "member-3"}}
	// The storage under the leader stalls: a grant answers only when the
	// stall ends or its context does.
	grant := func(ctx context.Context) ([]store.ClusterTransportMember, error) {
		grants.Add(1)
		select {
		case <-stall:
			return members, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	// The list was last confirmed longer ago than the proof window, and
	// within the limit a member's own admission is carried on renewals
	// that get no answer.
	aged := memberRouteMembershipAge() + time.Second
	confirmed := func(maxAge time.Duration) ([]store.ClusterTransportMember, bool) {
		if aged > maxAge {
			return nil, false
		}
		return members, true
	}
	pick := func(name string) func([]store.ClusterTransportMember) string {
		return func(list []store.ClusterTransportMember) string {
			for _, member := range list {
				if member.KeyFingerprint == name {
					return name
				}
			}
			return ""
		}
	}
	admission := newMemberRouteGrants(grant)
	c := newForwardClusterWith(t, func(m *forwardMember) {
		if m.id != 1 {
			return
		}
		m.forward.mu.Lock()
		m.forward.authorize = func(ctx context.Context, cert *x509.Certificate) error {
			admissions.Add(1)
			key, err := admission.memberRouteKey(ctx, confirmed, pick(cert.Subject.CommonName))
			if err != nil {
				return err
			}
			if key == "" {
				return errors.New("member session peer is not live and admitted")
			}
			return nil
		}
		m.forward.mu.Unlock()
	}, 1, 2, 3)
	t.Cleanup(func() { close(stall) })
	proxy := newCutProxy(t, c.members[1].route.Addr().String())
	c.members[3].forward.SetMemberRoute(1, proxy.addr())
	started := time.Now()
	c.lead(1)
	follower := c.members[3]
	waitReadyz(t, follower, http.StatusOK, "", 10*time.Second)

	// Longer than two failed probes and the floor after them, every
	// connection the follower holds to the leader is torn down, so each
	// probe and each forwarded request needs a new admission.
	until := time.Now().Add(2*memberReachInterval + 2*memberReachTimeout + 2*time.Second)
	for time.Now().Before(until) {
		proxy.reset()
		if status, refusal := readyz(t, follower); status != http.StatusOK {
			t.Fatalf("follower readyz = %d %q while only the leader's grant stalls", status, refusal)
		}
		if status, body, _ := forwardGet(t, follower.public.URL+"/api/v1/nodes"); status != http.StatusOK || !strings.HasPrefix(body, "member=1 ") {
			t.Fatalf("business through the follower while the leader's grant stalls = %d %q", status, body)
		}
		time.Sleep(300 * time.Millisecond)
	}
	if verdict := probedVerdict(follower, 1); verdict == "down" {
		t.Fatalf("the follower judged its route to the leader down while only the leader's grant stalled")
	}
	// One grant runs at a time, however many connections wait on it; it
	// ends at the grant timeout.
	maxGrants := int32(time.Since(started)/store.ClusterMembershipGrantTimeout) + 1
	if n := grants.Load(); n > maxGrants || admissions.Load() <= n {
		t.Fatalf("%d admissions took %d grants; want them to share at most %d", admissions.Load(), n, maxGrants)
	}
	t.Logf("%d admissions shared %d grants", admissions.Load(), grants.Load())
}

// The admission's own rules, one at a time, on a list older than the proof
// window that names the peer while the grant stalls.
func TestMemberRouteKeyWaitsForAStalledGrantOnlyAsLongAsThePatience(t *testing.T) {
	members := []store.ClusterTransportMember{{ID: 1, KeyFingerprint: "local"}, {ID: 2, KeyFingerprint: "peer"}}
	aged := func(maxAge time.Duration) ([]store.ClusterTransportMember, bool) {
		if memberRouteMembershipAge()+time.Second > maxAge {
			return nil, false
		}
		return members, true
	}
	pick := func(list []store.ClusterTransportMember) string {
		for _, member := range list {
			if member.KeyFingerprint == "peer" {
				return "peer"
			}
		}
		return ""
	}
	if memberRouteGrantPatience >= memberReachTimeout {
		t.Fatalf("patience %s is not shorter than the probe timeout %s", memberRouteGrantPatience, memberReachTimeout)
	}

	t.Run("a caller with no deadline is answered from the list at the patience", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		var grantCtx atomic.Pointer[context.Context]
		grants := newMemberRouteGrants(func(ctx context.Context) ([]store.ClusterTransportMember, error) {
			grantCtx.Store(&ctx)
			select {
			case <-release:
				return members, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		caller, cancel := context.WithCancel(t.Context())
		started := time.Now()
		key, err := grants.memberRouteKey(caller, aged, pick)
		waited := time.Since(started)
		if err != nil || key != "peer" {
			t.Fatalf("key=%q err=%v", key, err)
		}
		if waited < memberRouteGrantPatience-50*time.Millisecond || waited > memberRouteGrantPatience+500*time.Millisecond {
			t.Fatalf("waited %s for the stalled grant; want about %s", waited, memberRouteGrantPatience)
		}
		// The grant goes on for the next connection after its caller is gone.
		cancel()
		if ctx := grantCtx.Load(); ctx == nil || (*ctx).Err() != nil {
			t.Fatalf("the grant ended with its first caller")
		}
		// A connection that comes after the patience has run out on the
		// grant in flight is answered at once.
		started = time.Now()
		if key, err := grants.memberRouteKey(t.Context(), aged, pick); err != nil || key != "peer" {
			t.Fatalf("later caller: key=%q err=%v", key, err)
		}
		if waited := time.Since(started); waited > 200*time.Millisecond {
			t.Fatalf("a later caller waited %s on a grant already past the patience", waited)
		}
	})

	t.Run("callers meanwhile share one grant", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		var count atomic.Int32
		grants := newMemberRouteGrants(func(ctx context.Context) ([]store.ClusterTransportMember, error) {
			count.Add(1)
			select {
			case <-release:
				return members, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		done := make(chan error, 20)
		for range 20 {
			go func() {
				key, err := grants.memberRouteKey(t.Context(), aged, pick)
				if err == nil && key != "peer" {
					err = errors.New("wrong key " + key)
				}
				done <- err
			}()
		}
		for range 20 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		if n := count.Load(); n != 1 {
			t.Fatalf("20 admissions took %d grants", n)
		}
	})

	t.Run("an answer within the patience decides", func(t *testing.T) {
		refusing := newMemberRouteGrants(func(context.Context) ([]store.ClusterTransportMember, error) {
			time.Sleep(memberRouteGrantPatience / 4)
			return nil, store.ErrClusterAdmissionRejected
		})
		if key, err := refusing.memberRouteKey(t.Context(), aged, pick); key != "" || !errors.Is(err, store.ErrClusterAdmissionRejected) {
			t.Fatalf("a refusal within the patience: key=%q err=%v", key, err)
		}
		removed := newMemberRouteGrants(func(context.Context) ([]store.ClusterTransportMember, error) {
			return members[:1], nil
		})
		if key, err := removed.memberRouteKey(t.Context(), aged, pick); key != "" || err != nil {
			t.Fatalf("a list without the peer within the patience: key=%q err=%v", key, err)
		}
		unanswered := newMemberRouteGrants(func(context.Context) ([]store.ClusterTransportMember, error) {
			return nil, store.ErrClusterMembershipObservationTimeout
		})
		if key, err := unanswered.memberRouteKey(t.Context(), aged, pick); key != "peer" || err != nil {
			t.Fatalf("no answer within the patience: key=%q err=%v", key, err)
		}
	})

	t.Run("a grant older than the call does not refuse a peer it does not name", func(t *testing.T) {
		// No list names the peer, as for a member admitted since the
		// last confirmation; the grant in flight started before it was.
		none := func(time.Duration) ([]store.ClusterTransportMember, bool) { return nil, false }
		release := make(chan struct{})
		var count atomic.Int32
		grants := newMemberRouteGrants(func(ctx context.Context) ([]store.ClusterTransportMember, error) {
			if count.Add(1) == 1 {
				<-release
				return members[:1], nil
			}
			return members, nil
		})
		first := make(chan string, 1)
		go func() {
			key, _ := grants.memberRouteKey(t.Context(), none, pick)
			first <- key
		}()
		for count.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(10 * time.Millisecond)
		late := make(chan string, 1)
		go func() {
			key, err := grants.memberRouteKey(t.Context(), none, pick)
			if err != nil {
				key = "error: " + err.Error()
			}
			late <- key
		}()
		time.Sleep(20 * time.Millisecond)
		close(release)
		if key := <-late; key != "peer" {
			t.Fatalf("the late caller got %q from the older grant", key)
		}
		// The call that started the older grant is answered by it.
		if key := <-first; key != "" {
			t.Fatalf("the first caller got %q", key)
		}
		if n := count.Load(); n != 2 {
			t.Fatalf("%d grants, want the older one and one fresh", n)
		}
	})

	t.Run("the caller's own cancellation is not a missing answer", func(t *testing.T) {
		grants := newMemberRouteGrants(func(ctx context.Context) ([]store.ClusterTransportMember, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		caller, cancel := context.WithCancel(t.Context())
		cancel()
		if key, err := grants.memberRouteKey(caller, aged, pick); key != "" || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled caller: key=%q err=%v", key, err)
		}
	})
}
