package app

import (
	"context"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/server/leaderterm"
)

// businessWorkers are the loops that run beside the business handlers of one
// Run, or of one business generation of a cluster member: started together
// once the handlers can be reached, and stopped together, in the one order
// that lets each final write land before its store stops taking writes.
type businessWorkers struct {
	app *App
	// bg tracks every loop that runs on the shared ctx; see backgroundGroup
	// in shutdown.go (proxyAcct/RunMetrics track their own).
	bg            backgroundGroup
	acctCancel    context.CancelFunc
	acctDone      <-chan struct{}
	metricsCancel context.CancelFunc
	metricsDone   <-chan struct{}
	logsCancel    context.CancelFunc
	logsDone      <-chan struct{}
	stopped       sync.Once
}

// businessWorkerPlan is every background loop of a business generation with
// its placement among the members of a cluster (ADR 0109 decision 2, the
// worker placement amendment). A loop is started only from here: the
// leader-only ones run in this member's leadership terms (runLeaderTerm), the
// others for the whole generation. TestBusinessWorkersStartOnlyFromThePlan
// fails when startBusinessWorkers starts a loop of its own.
func (a *App) businessWorkerPlan() (leaderterm.Plan, error) {
	workers := []leaderterm.Worker{
		// Reconcile deployments into instances and dispatch Agent upgrades.
		leaderterm.Leader("controller", func(ctx context.Context) { a.agentUpgrades.RunBeside(ctx, a.ctrl.Run) }),
		// Flip stale-online nodes to offline as a safety net, by the leader's
		// clock.
		leaderterm.Leader("stale_nodes", a.staleLoop),
		// Bound the deployment event timeline.
		leaderterm.Leader("event_retention", a.eventRetentionLoop),
		// Remove Kubernetes and Slurm nodes that left their cluster.
		leaderterm.Leader("cluster_nodes", a.clusterNodeLoop),
		// Reconnect nodes that listen for reverse server_dial sessions.
		leaderterm.Leader("server_dial_redial", func(ctx context.Context) {
			a.hub.RunServerDialReconnect(ctx, a.cfg.ServerDialReconnectInterval)
		}),
		// The independent SSH path after ordinary reconnects exhaust.
		leaderterm.Leader("ssh_recovery", a.recovery.Run),
		// Verify each PD prefill instance's KV handoff once.
		leaderterm.Leader("pd_verifier", func(ctx context.Context) { runPDVerifier(ctx, a.termStore, a.proxy, a.obs.TSDB()) }),
		// Schedules, auto sleep, waiting wakes and the residency arbiter.
		leaderterm.Leader("automation", a.runAutomation),
		leaderterm.Leader("health_checks", a.health.Run),
		leaderterm.Leader("card_health", a.cards.run),
		leaderterm.Leader("usage_report", a.usage.Run),
		leaderterm.Leader("notices", a.notices.Run),
		// The batches in progress, resumed from their checkpoints.
		leaderterm.Leader("batches", a.runBatches),
		// Benchmark admission and server-origin execution (ADR 0124).
		leaderterm.Leader("benchmarks", a.benchmarks.RunTerm),
		leaderterm.Every("node_queues", "persists the reports of the agent sessions this member holds; a member without sessions has none queued",
			func(ctx context.Context) { a.hub.RunNodeQueues(ctx) }),
	}
	if a.obs != nil {
		workers = append(workers,
			leaderterm.Every("ops_statistics", "keeps this member's own stats.db (flushes, roll-ups, retention) and adds the token usage of the requests this member served, each member its own increments; the replicated roll-up and retention are usage_rollup's", a.ops.run),
			leaderterm.Every("ops_scheduling_replay", "rebuilds this member's in-memory scheduling activity from the event log", a.ops.replayScheduling),
			// The server's own error-level slog records become searchable
			// server-source logs instead of living only in the process's
			// rotated file.
			leaderterm.Every("self_logs", "keeps this member's own server log, which no other member holds", func(ctx context.Context) { a.obs.RunSelfLogs(ctx, a.selfLog) }),
			// The replicated token usage's day roll-ups, retention and the
			// one-off fill from the request log: one member writes them.
			leaderterm.Leader("usage_rollup", a.ops.runUsageMaintenance),
			leaderterm.Leader("usage_backfill", a.ops.backfill),
		)
	}
	if a.telemetry != nil {
		// The telemetry export following its replicated setting.
		workers = append(workers, leaderterm.Every("telemetry_follow", "applies the replicated telemetry export setting to this member's own exporter, which exports the requests this member served", a.telemetry.run))
	}
	if a.ext != nil {
		workers = append(workers, a.ext.services...)
	}
	return leaderterm.NewPlan(workers...)
}

// runAutomation runs the scheduling automation for one leadership term, on a
// new evaluator: its idle clocks start with the term.
func (a *App) runAutomation(ctx context.Context) {
	runAutomation(ctx, a.termStore, a.proxy, a.proxyAcct, a.obs.hostMemory(), a.scaleReplicas, a.ctrl.PlacementWaits(), a.ctrl.Orders(), a.wake, a.platformLimiter(), a.log)
}

// runBatches executes the batches in progress for one leadership term and
// waits for their executors when it ends; the next term resumes them from
// their checkpoints. A start that fails (the database is often busy right
// after a leader change) is tried again within the term, from 2 s doubling
// up to a minute.
func (a *App) runBatches(ctx context.Context) {
	for wait := 2 * time.Second; ; wait = min(2*wait, time.Minute) {
		err := a.batches.Start(ctx)
		if err == nil {
			break
		}
		a.log.Warn("batch executor not started; retried", "err", err, "in", wait)
		select {
		case <-ctx.Done():
			a.batches.Wait()
			return
		case <-time.After(wait):
		}
	}
	<-ctx.Done()
	a.batches.Wait()
}

// startBusinessWorkers starts the loops on ctx. They stop when ctx ends;
// stop waits for them.
func (a *App) startBusinessWorkers(ctx context.Context) *businessWorkers {
	w := &businessWorkers{app: a}
	plan, err := a.businessWorkerPlan()
	if err != nil {
		// assembleBusiness refuses such a plan, so this is not reached; no
		// worker runs without a placement.
		a.log.Error("background workers not started", "err", err)
	}
	for _, worker := range plan.EveryMember() {
		w.bg.start(func() { worker.Run(ctx) })
	}
	leaders := plan.LeaderOnly()
	w.bg.start(func() { a.runLeaderTerm(ctx, leaders) })
	// Metrics and log ingest and the proxy accounting run on every member
	// (each keeps this member's own data), each on its OWN context, never the
	// shared shutdown ctx: the proxy accountant's final flush (see acctDone
	// below) is only enqueued into the metrics ingest queue partway through
	// the accountant's OWN ctx.Done handling, which takes up to
	// proxy.finalFlushWaitTimeout. If RunMetrics reacted to the same ctx, it
	// would very likely have already drained whatever was queued at that
	// instant and returned - with nothing left running to ever pick up the
	// accountant's later enqueue, silently dropping it. Keeping it on a
	// separate context lets Run stop it explicitly, after stopProxyAccounting
	// confirms the accountant (and therefore its final enqueue) is done - see
	// stopMetricsIngest. RunMetrics also prunes metrics and logs beyond the
	// retention window (--metrics-retention, default 72h).
	metricsCtx, metricsCancel := context.WithCancel(context.Background())
	logsCtx, logsCancel := context.WithCancel(context.Background())
	metricsDone := make(chan struct{})
	logsDone := make(chan struct{})
	if a.obs != nil {
		go func() {
			defer close(logsDone)
			a.obs.RunLogs(logsCtx)
		}()
		go func() {
			defer close(metricsDone)
			a.obs.RunMetrics(metricsCtx)
		}()
	} else {
		close(metricsDone)
		close(logsDone)
	}
	// Accounting stops after requests have actually returned, including ones
	// whose HTTP connection was force-closed. Its final enqueue then precedes
	// the metrics loop's final drain (stopRun).
	acctCtx, acctCancel := context.WithCancel(context.Background())
	acctDone := make(chan struct{})
	go func() {
		defer close(acctDone)
		a.proxyAcct.Run(acctCtx)
	}()
	w.acctCancel, w.acctDone = acctCancel, acctDone
	w.metricsCancel, w.metricsDone = metricsCancel, metricsDone
	w.logsCancel, w.logsDone = logsCancel, logsDone
	return w
}

// stop waits for the loops after their ctx has ended and no handler can
// produce more work, then stops accounting, metrics and log ingest in that
// order. The App's stores stay open; Close releases them.
func (w *businessWorkers) stop() {
	w.stopped.Do(func() {
		a := w.app
		w.bg.wait() // Batch/automation producers may still complete gateway requests.
		w.acctCancel()
		a.stopProxyAccounting(w.acctDone)
		a.stopMetricsIngest(w.metricsCancel, w.metricsDone)
		w.logsCancel()
		<-w.logsDone
		a.flushRequestSinks()
	})
}
