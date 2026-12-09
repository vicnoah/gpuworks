//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/inferencecatalog/packages"
	"gpuworks.ai/gpuworks/internal/server/requestdrain"
	"gpuworks.ai/gpuworks/internal/server/restorehold"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// memberRuntime is the haRuntime of a server on a replicated store, in one
// of three roles:
//
//   - a closed member (its App has joinedClosed set): a joining or
//     established member. The App has no business; Run serves the closed
//     listener, proves the member's materials against the cluster and opens
//     business generations while the proof holds.
//   - a generation (borrowed): the business App of one such generation. It
//     borrows the closed member's store, listeners and enrollment endpoint.
//   - a single member, whose business is open on its own store.
type memberRuntime struct {
	// admitted is the request set of the closed member's generation: the
	// generation runtime is assembled inside the closed App, so the member
	// route needs the owner's accessor (generation_requests.go).
	admitted func() *requestdrain.Set
	// member is what New established before any store; a closed member
	// assembles every generation from it.
	member closedMember
	// bundle is the local enrollment material; nil on a single member that
	// was never initialized as a cluster.
	bundle *enrollmentBundle
	// owner is the closed member's enrollment endpoint a generation prepares
	// its routes for; holdScheduling keeps a restored member from scheduling
	// until the old member is confirmed isolated.
	owner          *enrollmentServer
	borrowed       bool
	holdScheduling bool
	// business is the App whose requests this runtime admits.
	business *App
	// refusals is the member's record of the business requests it refused.
	// One record serves the closed member and every generation after it.
	refusals *businessRefusals
	// forward hands business requests to the member that leads, and serves
	// what the other members hand over (member_forward.go).
	forward *memberForward
	// certificates holds the member's certificate renewer once it runs. A
	// generation shares its closed member's.
	certificates *atomic.Pointer[memberCertificateRenewer]
	// route is the member route of the generation serving now, shared by
	// the closed member and its generations (cluster_upgrade_rolling.go).
	route *memberRoute
	// clock is the member's clock verdict (member_clock_skew.go): the
	// forwarder of every generation borrows it, so a rebuilt business stack
	// keeps the verdict (GWKS-958). nil leaves each forwarder its own.
	clock *memberClockVerdict
	// reach is the member's verdict on its route to the leader
	// (member_forward_reach.go), borrowed the same way (GWKS-959). nil
	// leaves each forwarder its own.
	reach *memberReachVerdict
	// upgradeHold is what the member knows of a cluster upgrade it is part
	// of, shared by its gate, its forwarder and its proof worker
	// (cluster_upgrade_hold.go). nil on a member that never closes for one.
	upgradeHold *clusterUpgradeHold
	// grace is the closed member's proof-expiry grace window, borrowed by
	// each generation: its controller stops and its member route refuses
	// while the window is open (closed_business_grace.go). nil has none.
	grace *proofGrace
	// gate is the closed member's business gate, borrowed by each
	// generation: its readiness rule on the member's proof is what the
	// member's answers say about readiness (memberHealthAnswers). nil has
	// none.
	gate *businessHandlerGate
	// stopping: the member's process stops (markServerStopping), so the
	// hub of every business generation, a late one included, keeps its
	// nodes' state as their sessions end.
	stopping atomic.Bool
}

// startCertificateRenewal runs the member's certificate renewer on st until
// ctx ends (docs/adr/0119). wait runs it.
func (r *memberRuntime) startCertificateRenewal(ctx context.Context, a *App, wait *sync.WaitGroup) {
	renewer := newMemberCertificateRenewer(r.bundle, a.store, a.cfg, a.log)
	if renewer == nil || r.certificates == nil {
		return
	}
	r.certificates.Store(renewer)
	wait.Go(func() { renewer.run(ctx) })
}

// certificateExpiresAt is when the first certificate this member presents
// runs out; zero on a member without one.
func (r *memberRuntime) certificateExpiresAt() time.Time {
	if r.certificates != nil {
		if renewer := r.certificates.Load(); renewer != nil {
			return renewer.expiresAt()
		}
	}
	if leaf := r.bundle.leaf(); leaf != nil {
		return leaf.NotAfter
	}
	return time.Time{}
}

// newJoiningMemberRuntime is the runtime of a member with a join marker.
func newJoiningMemberRuntime(member closedMember) (*memberRuntime, error) {
	return newClosedMemberRuntime(member)
}

// newEstablishedMemberRuntime is the runtime of a member of an established
// multi-member cluster.
func newEstablishedMemberRuntime(member closedMember) (*memberRuntime, error) {
	return newClosedMemberRuntime(member)
}

func newClosedMemberRuntime(member closedMember) (*memberRuntime, error) {
	bundle, err := readEnrollmentBundle(member.cfg.DataDir, false)
	if err != nil {
		return nil, err
	}
	return &memberRuntime{member: member, bundle: bundle, refusals: newBusinessRefusals(), upgradeHold: newClusterUpgradeHold(member.log), certificates: new(atomic.Pointer[memberCertificateRenewer]), route: &memberRoute{}, clock: new(memberClockVerdict), reach: new(memberReachVerdict)}, nil
}

// newSingleMemberRuntime is the runtime of a single member whose business is
// open on st.
func newSingleMemberRuntime(cfg Config, bundle *enrollmentBundle) (*memberRuntime, error) {
	hold, err := restorehold.SchedulingIsolationRequired(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	return &memberRuntime{bundle: bundle, holdScheduling: hold, refusals: newBusinessRefusals(), certificates: new(atomic.Pointer[memberCertificateRenewer]), route: &memberRoute{}, clock: new(memberClockVerdict), reach: new(memberReachVerdict)}, nil
}

func (r *memberRuntime) generation() bool { return r.borrowed }

func (r *memberRuntime) clusterMember() bool { return r.borrowed || r.bundle != nil }

func (r *memberRuntime) assemble(a *App, signer *auth.TokenSigner, catalog *packages.Store) error {
	r.business = a
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := verifyEnrollmentState(ctx, a.store, r.bundle)
	cancel()
	if err != nil {
		return err
	}
	if r.borrowed {
		// The generation serves stored deployments as they are: another
		// member may be launching from them while this one opens.
		if err := requireNormalizedLaunchConfigs(a.store); err != nil {
			return err
		}
	}
	enrollment, err := prepareEnrollmentServerWithOwner(r.bundle, a.store, signer, a.log, catalog, r.owner, a.singleMemberObservation(r))
	if err != nil {
		return err
	}
	a.enrollment = enrollment
	if r.holdScheduling {
		state := BeginDisasterRecovery()
		a.disaster = &state
	}
	return nil
}

func (r *memberRuntime) runClosed(ctx context.Context, a *App) (bool, error) {
	if err := a.prepareEntry(); err != nil {
		return true, err
	}
	if !a.joinedClosed {
		return false, nil
	}
	return true, a.runClosedJoined(ctx)
}

func (r *memberRuntime) handler(next http.Handler) http.Handler {
	next = r.refusals.serving(next)
	if a := r.business; a != nil && a.log != nil && r.refusals != nil {
		r.refusals.log.Store(a.log)
	}
	if a := r.business; a != nil && a.store != nil && a.hub != nil {
		r.forward = newMemberForward(a.log, r.refusals, a.store.ObservedActionLeader, a.hub.SessionCount, a.hub.DropSessions)
		r.forward.trust = a.proxyTrust
		r.lendMemberState(r.forward)
		// The reader runs with the member route (ServeMemberSessions). A
		// server with no noted route identity or no enrollment bundle never
		// starts that route, so it has no reader; its readyz answers as a
		// server that is no member does, rather than 503 with no code forever
		// (ADR 0109 decision 14).
		if _, routed := a.store.ClusterSessionRoute(); routed && r.bundle != nil {
			r.forward.readiness = newMemberReadiness(a.store, a.log)
		}
		// Routes follow the membership the material proof keeps
		// confirming, not the members of the moment the database opened.
		st := a.store
		r.forward.members = func() ([]store.ClusterTransportMember, bool) {
			return st.ConfirmedClusterMembership(memberRouteMembershipAge())
		}
		// Admission comes first on either end: a member whose business is
		// not ready neither serves nor forwards.
		r.forward.local = memberServiceHandler(next, a, r.refusals)
		// A generation's requests count in its closed member's request set;
		// a single member has none (nil).
		r.forward.admitted = r.admitted
		r.forward.agents = newMemberAgentRelay(r.forward, a.hub)
		a.hub.SetReconnectGrace(memberReconnectGrace(r.forward))
		r.forward.answers = a.memberAnswerer
		r.forward.files = a.memberFileReceiver
		if r.route != nil {
			r.route.current.Store(r.forward)
		}
		// The forwarder serving now is the route half of rule 3's clear.
		r.upgradeHold.setRouteReady(r.forward.routeReadyForReopening)
		return memberServiceHandler(r.forward.wrap(next), a, r.refusals)
	}
	return memberServiceHandler(next, r.business, r.refusals)
}

// lendMemberState hands a forwarder what the member process owns rather than
// one business generation: the upgrade hold and the clock and route
// verdicts. Every generation's forwarder gets the same, so a business stack
// rebuilt in the process keeps them (GWKS-958, GWKS-959). A runtime without
// a holder leaves the forwarder its own.
func (r *memberRuntime) lendMemberState(f *memberForward) {
	f.hold = r.upgradeHold
	if r.clock != nil {
		f.clock = r.clock
	}
	if r.reach != nil {
		r.reach.forNewRelay()
		f.reach = r.reach
	}
}

// start runs what a single member keeps beside business. A generation is
// never run: its closed member owns these loops.
func (r *memberRuntime) start(ctx context.Context, a *App, failed chan<- error) (func(), error) {
	stopSessions, err := a.routeClusterMemberSessions(ctx, a.memberSessions())
	if err != nil {
		return nil, err
	}
	closeSessions := func() {
		if stopSessions == nil {
			return
		}
		if err := stopSessions(); err != nil {
			a.log.Warn("member session route did not close cleanly", "err", err)
		}
	}
	if a.enrollment != nil {
		if err := a.enrollment.Start(ctx); err != nil {
			closeSessions()
			return nil, err
		}
	}
	var control sync.WaitGroup
	if a.store.TransportAuthorizationEnabled() {
		control.Go(func() {
			runTransportAuthorization(ctx, a.store.RefreshTransportAuthorization, a.log, time.Second, 5*time.Second)
		})
	}
	if a.enrollment != nil {
		r.startCertificateRenewal(ctx, a, &control)
	}
	if a.enrollment != nil {
		// The enrollment owner tracks every material iteration and bounds its
		// shutdown. Waiting here could block forever in a filesystem sync.
		go a.runMaterialReplication(ctx, time.Minute)
		go func() {
			err := a.enrollment.Wait()
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				err = errors.New("enrollment HTTPS server stopped unexpectedly")
			}
			select {
			case failed <- err:
			default:
			}
		}()
	}
	return func() {
		control.Wait()
		closeSessions()
		a.stopEnrollment()
	}, nil
}

func (r *memberRuntime) runLeaderTerm(ctx context.Context, a *App, run func(context.Context)) {
	a.runLeaderController(ctx, r.grace, run)
}

// beforeClose keeps a member's store and runtime lease until every in-flight
// material proof and request has left it.
func (r *memberRuntime) beforeClose(a *App) error {
	if r.borrowed {
		return nil
	}
	return a.withdrawMember(enrollmentShutdownTimeout)
}

func (r *memberRuntime) afterClose(a *App) error {
	if a.joinedRaft == nil {
		return nil
	}
	return a.joinedRaft.Close()
}

// withdrawMember stops the member's business generation, material requests
// and material proof, each within timeout. A failure leaves all three with
// the App for a later Close.
func (a *App) withdrawMember(timeout time.Duration) error {
	businessCtx, businessCancel := context.WithTimeout(context.Background(), timeout)
	err := a.stopClosedBusiness(businessCtx)
	businessCancel()
	if err != nil {
		return err
	}
	if a.enrollment != nil && a.enrollment.materialRequests != nil {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if err := a.enrollment.materialRequests.withdraw(ctx); err != nil {
			// A forced listener close does not wait for a handler that ignores
			// cancellation. Keep Store and its runtime lease for a later retry.
			return err
		}
	}
	a.materialEligibilityMu.Lock()
	a.materialEligibilityClosed = true
	a.materialEligibilityMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// A proof stuck in external I/O may outlive cancellation. Its Store and
	// runtime lease stay owned by this App until a later Close drains it.
	return a.stopClosedMaterialEligibility(ctx)
}

// assembleBusinessGeneration builds one business generation on the closed
// member's store, from the enrollment material its current proof read.
func (a *App) assembleBusinessGeneration(bundle *enrollmentBundle, holdScheduling bool) (*App, error) {
	closed, ok := a.ha.(*memberRuntime)
	if !ok || !a.joinedClosed {
		return nil, errors.New("business generation requires a closed member")
	}
	member := closed.member
	if err := checkStoredPluginState(a.store); err != nil {
		return nil, err
	}
	// The cluster's key, never a new one: a member that lost master.key must
	// fail here rather than seal credentials no other member can open.
	master, err := enrollmentAppSecret(member.cfg, bundle, member.policy)
	if err != nil {
		return nil, err
	}
	generation := closed.generationRuntime(bundle, a.enrollment, holdScheduling, &a.proofGrace, a.businessHTTP, a.admittedRequests)
	staged, err := assembleBusiness(member.cfg, a.log, a.bus, a.store, master, generation)
	if err != nil {
		// A failed assembly has closed what it opened; the member's store
		// must not keep the credential key of a generation that never ran.
		a.store.SetSecretbox(nil)
		a.store.ReleaseNodeAdmission()
		return nil, err
	}
	return staged, nil
}

// generationRuntime is a business generation's runtime on this closed
// member: it borrows the closed member's enrollment and shares what lives
// for the member process, not for one generation (refusal counts, the
// certificate renewer, the member route, the upgrade hold, the clock and
// route verdicts). admitted is the
// owner's accessor for the request set of the generation it serves.
func (closed *memberRuntime) generationRuntime(bundle *enrollmentBundle, owner *enrollmentServer, holdScheduling bool, grace *proofGrace, gate *businessHandlerGate, admitted func() *requestdrain.Set) *memberRuntime {
	return &memberRuntime{bundle: bundle, owner: owner, borrowed: true, holdScheduling: holdScheduling,
		refusals: closed.refusals, upgradeHold: closed.upgradeHold, certificates: closed.certificates, route: closed.route, clock: closed.clock, reach: closed.reach, grace: grace, gate: gate, admitted: admitted}
}

// discardBusinessGeneration releases a generation that was assembled but
// never activated, and takes its credential key back off the member's store.
func (a *App) discardBusinessGeneration(staged *App) error {
	err := staged.Close()
	a.store.SetSecretbox(nil)
	a.store.ReleaseNodeAdmission()
	return err
}
