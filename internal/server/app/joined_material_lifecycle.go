//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// memberHTTPShutdownTimeout is how long a stopping member's public listener
// waits for its requests before it closes their connections.
const memberHTTPShutdownTimeout = 5 * time.Second

// memberBusinessStopTimeout bounds the business generation's drain when Run
// ends. The drain starts together with the listener's shutdown, and a request
// still running then ends only when the listener closes its connection, so
// the bound covers that shutdown and then enrollmentShutdownTimeout for the
// generation to finish. A stop that still cannot drain within it makes Run
// return an error; the service then ends failed, which is reported, not
// hidden (ADR 0112, decision 4).
const memberBusinessStopTimeout = memberHTTPShutdownTimeout + enrollmentShutdownTimeout

// memberStopWriteBudget is how long after a requested stop begins a call
// of the stopping member may wait for a database leader: a leader search or
// the writer admission queue (cluster.StopDeadline, which also gives each such
// wait an election window). A call on a connection to a leader is never cut,
// so with a majority the stop's writes (stop markers, lease releases, session
// ends, final flushes) commit as usual. Without a majority they are given up,
// logged and skipped, and the next start recovers from what the cluster
// holds (ADR 0112, decision 9).
const memberStopWriteBudget = enrollmentShutdownTimeout

// memberStopLeaderWaitEnd is how long after a requested stop begins any wait
// for a database leader may last at all, the grace and the retry of
// cluster.StopDeadline included. Each of those is a whole election timer,
// seconds on a slow tier, and the drain makes its writes one after another,
// so without this end a stop without a majority waits one timer per write
// and runs out of the generation's bound. memberStopDrainReserve of that
// bound is left for the drain's steps after the last wait (ADR 0112,
// decision 9), so that bound is not what ends a stop without a majority.
const memberStopLeaderWaitEnd = memberBusinessStopTimeout - memberStopDrainReserve

// memberStopDrainReserve is the part of the generation's stop bound kept for
// what the drain does after the end: per pool, at most one search that asks
// for cluster.StopEndProbe (none was cut by the end), each wait returning
// within cluster.StopCutLateness of its cut; calls that then fail at once;
// and the steps that do not wait for a leader (accounting and metrics stop
// on this member's own databases, the generation closes its own resources).
const memberStopDrainReserve = 2 * time.Second

// errStoppedMemberRun refuses a second Run of a member whose stop began: its
// store gives up every wait for a database leader from then on, so the
// member cannot serve again in this process.
var errStoppedMemberRun = errors.New("this cluster member has stopped; start a new server process to run it again")

func (a *App) runClosedJoinedWithMaterialInterval(ctx context.Context, materialInterval time.Duration) (resultErr error) {
	if a.store.StopBegun() {
		return errStoppedMemberRun
	}
	if runtime, ok := a.ha.(*memberRuntime); ok {
		// A Run stopped before its store was classified leaves StopBegun
		// false and may run again; it starts unmarked, before the mark below
		// can be taken.
		runtime.stopping.Store(false)
	}
	// Nothing in the member sees the caller's stop before the mark: the
	// proof's worker, the generation's drain and this Run's own select all
	// follow ctx, which ends only once the hub of the business generation is
	// marked (markServerStopping).
	ctx, cancel := cancelAfter(ctx, a.markServerStopping)
	defer cancel()
	log := a.log
	if log == nil {
		log = slog.Default()
	}
	tlsConfig, err := a.cfg.listenerTLS()
	if err != nil {
		return err
	}
	lns, err := a.listenPublic()
	if err != nil {
		return err
	}
	a.lnMu.Lock()
	if a.lns != nil {
		a.lnMu.Unlock()
		closeAll(lns)
		return errors.New("server app already running")
	}
	// The gate is the member's stable handler: business generations are
	// installed behind it and withdrawn from it while these sockets stay.
	server := &http.Server{Handler: a.http.Handler, ConnContext: connFunctions, TLSConfig: tlsConfig}
	a.http = server
	a.lns = lns
	a.lnMu.Unlock()
	defer func() {
		closeAll(lns)
		a.lnMu.Lock()
		a.lns = nil
		a.lnMu.Unlock()
	}()
	errc := make(chan error, len(lns))
	// Start the public listener before any quorum wait. Its stable gate keeps
	// business closed throughout classification and material construction.
	var serving backgroundGroup
	defer serving.wait()
	for _, ln := range lns {
		serving.start(func() {
			log.Info("server listening", "addr", ln.Addr().String(), "functions", ln.functions)
			var err error
			if tlsConfig != nil && publicTLSListener(ln) {
				err = server.ServeTLS(ln, "", "")
			} else {
				err = server.Serve(ln)
			}
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		})
	}
	materialDone := make(chan error, 1)
	go func() { materialDone <- a.runJoinedMaterialLifecycle(ctx, materialInterval) }()
	materialReturned := false
	defer func() {
		cancel()
		// Close is only supported after Run: classification must finish before
		// Close reads the Store and original session ownership fields.
		if !materialReturned {
			resultErr = errors.Join(resultErr, <-materialDone)
		}
	}()
	select {
	case <-ctx.Done():
		log.Info("shutting down")
		shutdown, done := context.WithTimeout(context.Background(), memberHTTPShutdownTimeout)
		defer done()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
		}
		closeConns(lns) // Shutdown leaves hijacked websocket connections open.
		return nil
	case err := <-errc:
		a.markServerStopping()
		_ = server.Close()
		return err
	case err := <-materialDone:
		materialReturned = true
		_ = server.Close()
		return err
	}
}

func (a *App) runJoinedMaterialLifecycle(run context.Context, materialInterval time.Duration) (resultErr error) {
	// The member's work stops only after its store has the stop's deadline,
	// so no write the stop causes can begin without it.
	ctx, cancel := context.WithCancel(context.WithoutCancel(run))
	defer cancel()
	stop := memberStopWrites{}
	defer context.AfterFunc(run, func() {
		stop.begin()
		cancel()
	})()
	initial := a.enrollment
	if initial != nil {
		if err := initial.Start(ctx); err != nil {
			if ctx.Err() != nil && err == ctx.Err() {
				return nil
			}
			return err
		}
		defer func() {
			shutdown, done := context.WithTimeout(context.Background(), enrollmentShutdownTimeout)
			defer done()
			if err := initial.Close(shutdown); err != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("close initial joined enrollment: %w", err))
			}
		}()
	}
	err := a.prepareJoinedMaterialRuntime(ctx)
	// Classification hands the store over even when the stop interrupts
	// what follows it.
	stop.bind(a.store)
	if err != nil {
		if ctx.Err() != nil && err == ctx.Err() {
			return nil
		}
		return err
	}
	if prepared := a.enrollment; prepared != nil && prepared != initial {
		if err := prepared.Start(ctx); err != nil {
			if ctx.Err() != nil && err == ctx.Err() {
				return nil
			}
			return err
		}
		defer func() {
			shutdown, done := context.WithTimeout(context.Background(), enrollmentShutdownTimeout)
			defer done()
			if err := prepared.Close(shutdown); err != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("close prepared joined enrollment: %w", err))
			}
		}()
	}
	if !a.legacyClosed {
		if err := a.startClosedMaterialEligibility(ctx); err != nil {
			return err
		}
		defer func() {
			shutdown, done := context.WithTimeout(context.Background(), enrollmentShutdownTimeout)
			defer done()
			if err := a.stopClosedMaterialEligibility(shutdown); err != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("stop joined material eligibility: %w", err))
			}
		}()
	}
	var control sync.WaitGroup
	if !a.legacyClosed && a.store.TransportAuthorizationEnabled() {
		control.Go(func() {
			runTransportAuthorization(ctx, a.closedTransportAuthorizationRefresh(a.store.RefreshTransportAuthorization), a.log, time.Second, 5*time.Second)
		})
	}
	if runtime, ok := a.ha.(*memberRuntime); ok && !a.legacyClosed {
		runtime.startCertificateRenewal(ctx, a, &control)
		// A leader that stalls past the election timeout hands over
		// (ADR 0125 decision 9); the stop waits for an attempt under way.
		defer runtime.startStallHandover(ctx, a)()
	}
	if !a.legacyClosed {
		// Each complete material iteration belongs to enrollment's tracker.
		// Its bounded Close retains unresolved work for a later App.Close.
		go a.runMaterialReplication(ctx, materialInterval)
		control.Go(func() { a.runClosedBusiness(ctx) })
	}
	defer func() {
		// The member's Run ends with this, however the lifecycle got here
		// (a failed enrollment server too): mark before cancel, which ends
		// the proof's worker and so starts the generation's drain.
		a.markServerStopping()
		cancel()
		control.Wait()
		shutdown, done := context.WithTimeout(context.Background(), memberBusinessStopTimeout)
		defer done()
		if err := a.stopClosedBusiness(shutdown); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("stop joined business generation: %w", err))
		}
	}()
	if a.enrollment == nil {
		<-ctx.Done()
		return nil
	}
	wait := make(chan error, 1)
	go func() { wait <- a.enrollment.Wait() }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-wait:
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			err = errors.New("joined material HTTPS server stopped unexpectedly")
		}
		// The member stops on its own failure: its stop gets the same
		// deadline as a requested one, before the deferred stops run. The
		// earlier error returns come before any business generation runs.
		stop.begin()
		return err
	}
}

// cancelAfter is a context that ends when parent does, but only once first
// has returned, so nothing that follows it sees parent's end before first's
// work. Its cancel ends it without first.
func cancelAfter(parent context.Context, first func()) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	stop := context.AfterFunc(parent, func() {
		first()
		cancel()
	})
	return ctx, func() {
		stop()
		cancel()
	}
}

// memberStopWrites gives the member's store the stop's deadline and end when
// the stop begins, or when the store is classified after that.
type memberStopWrites struct {
	mu            sync.Mutex
	store         *store.Store
	deadline, end time.Time
}

func (w *memberStopWrites) begin() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.deadline.IsZero() {
		began := time.Now()
		w.deadline, w.end = began.Add(memberStopWriteBudget), began.Add(memberStopLeaderWaitEnd)
	}
	w.store.BoundForStop(w.deadline, w.end)
}

func (w *memberStopWrites) bind(st *store.Store) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.store = st
	if !w.deadline.IsZero() {
		st.BoundForStop(w.deadline, w.end)
	}
}
