package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
)

// A batch deletion at its limit holds the store's single writer for one
// transaction (docs/dev/batch-operations.md, 规模): 200 models, each with
// two file rows and a stopped deployment that goes with it, are deleted while
// heartbeats keep writing, and every round is judged:
//
//   - the batch's transaction holds the writer at most 100 ms, the rules
//     page's target. The store has one writer connection (SetMaxOpenConns(1)),
//     so the transaction holds it from BEGIN to COMMIT, its reads included;
//     that span is measured on the transaction itself (holdTimer), not as the
//     call's wall time, which also counts the wait for the connection behind
//     a heartbeat;
//   - no heartbeat written during the batch takes longer than the batch may
//     hold the writer plus what a heartbeat takes with no batch running. The
//     rules page states no figure of its own for heartbeats; this is what
//     "within budget" means when the batch holds the writer within its
//     target: a heartbeat waits for the batch, then writes.
//
// It measures wall time on a database file (an in-memory database skips the
// fsync a commit costs), so it runs on request on an idle host, as the other
// load cases do (docs/dev/testing.md, 负载用例):
//
//	GPUWORKS_TEST_PERF=1 go test -count=1 -v -run '^TestDeleteModelsAtTheLimitHoldsTheWriterBriefly$' ./internal/server/store/
//
// Under the race detector, which slows every statement by an amount that has
// nothing to do with the code, the rounds are logged and not judged: the one
// exception. TestDeleteModelsRunsAsManyStatementsForAnyBatchSize holds what
// keeps the hold short in the default suite.
func TestDeleteModelsAtTheLimitHoldsTheWriterBriefly(t *testing.T) {
	if os.Getenv("GPUWORKS_TEST_PERF") != "1" {
		t.Skip("write-lock hold on a database file; set GPUWORKS_TEST_PERF=1 on an idle host to run (full command in the test's doc comment)")
	}
	const (
		items  = 200
		rounds = 3
		nodes  = 8
		target = 100 * time.Millisecond
	)
	s, err := Open(filepath.Join(t.TempDir(), "gpuworks.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for i := range nodes {
		if _, err := s.RegisterNode(fmt.Sprintf("hb-%d", i), HashToken("t"), fmt.Sprintf("hb-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	batches := make([][]uint, rounds)
	for r := range rounds {
		for i := range items {
			name := fmt.Sprintf("scale-%d-%d", r, i)
			m, err := s.UpsertModel(&Model{Source: "huggingface", SourceID: "org/" + name, Revision: "main", Name: name})
			if err != nil {
				t.Fatal(err)
			}
			for n := range 2 {
				if err := s.DB().Create(&ModelFile{ModelID: m.ID, NodeID: uint(n + 1), StorageID: 1, Path: fmt.Sprintf("/m/%s/%d", name, n), State: proto.MFPresent}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.CreateDeployment(&Deployment{Name: "stopped-" + name, ServedName: "stopped-" + name, ModelID: m.ID, State: DeployStopped}); err != nil {
				t.Fatal(err)
			}
			batches[r] = append(batches[r], m.ID)
		}
	}
	timer := timeWriterHolds(s)

	// heartbeats writes heartbeats for 8 nodes, as the fleet batches them per
	// tick, until stop closes, and answers the slowest and how many.
	heartbeats := func(stop <-chan struct{}) (func() (time.Duration, int), error) {
		var mu sync.Mutex
		var slowest time.Duration
		var count int
		var failed error
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				seen := make(map[string]time.Time, nodes)
				for i := range nodes {
					seen[fmt.Sprintf("hb-%d", i)] = time.Now().UTC()
				}
				began := time.Now()
				err := s.TouchNodesAt(seen)
				took := time.Since(began)
				mu.Lock()
				if err != nil && failed == nil {
					failed = err
				}
				count++
				slowest = max(slowest, took)
				mu.Unlock()
				time.Sleep(time.Millisecond)
			}
		}()
		return func() (time.Duration, int) {
			wg.Wait()
			mu.Lock()
			defer mu.Unlock()
			if failed != nil {
				t.Errorf("heartbeat: %v", failed)
			}
			return slowest, count
		}, nil
	}

	for r, ids := range batches {
		// What a heartbeat takes with no batch running.
		stop := make(chan struct{})
		alone, _ := heartbeats(stop)
		time.Sleep(200 * time.Millisecond)
		close(stop)
		baseline, _ := alone()

		stop = make(chan struct{})
		during, _ := heartbeats(stop)
		time.Sleep(20 * time.Millisecond) // heartbeats are flowing before the batch starts
		out, err := s.DeleteModels(ids, true, PlatformProcess)
		time.Sleep(20 * time.Millisecond) // and keep flowing after it
		close(stop)
		slowest, count := during()
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range out {
			if o.Err != nil || len(o.Deployments) != 1 {
				t.Fatalf("model %d: err=%v deployments=%d", o.ID, o.Err, len(o.Deployments))
			}
		}
		var left int64
		if err := s.DB().Model(&Model{}).Where("id IN ?", ids).Count(&left).Error; err != nil || left != 0 {
			t.Fatalf("%d models left (%v)", left, err)
		}
		held, ok := timer.take()
		if !ok {
			t.Fatalf("round %d: no transaction deleted the models", r+1)
		}
		budget := target + baseline
		t.Logf("round %d: the batch held the writer %v (target %v); %d heartbeats alongside, slowest %v (budget %v: the target plus %v, the slowest heartbeat alone); race=%v",
			r+1, held, target, count, slowest, budget, baseline, raceDetectorEnabled)
		if count == 0 {
			t.Fatalf("round %d: no heartbeat was written alongside the batch", r+1)
		}
		if raceDetectorEnabled {
			continue
		}
		if held > target {
			t.Errorf("round %d: the batch held the writer %v, over the %v target", r+1, held, target)
		}
		if slowest > budget {
			t.Errorf("round %d: a heartbeat took %v alongside the batch, over %v", r+1, slowest, budget)
		}
	}
}

// holdTimer times, on the store's writer, the transaction that deletes model
// rows: from the moment BEGIN has the connection to the moment COMMIT
// returns.
type holdTimer struct {
	mu   sync.Mutex
	held []time.Duration
}

// timeWriterHolds wraps s's writer pool so its transactions are timed.
func timeWriterHolds(s *Store) *holdTimer {
	timer := &holdTimer{}
	pool := &timedPool{ConnPool: s.db.ConnPool, timer: timer}
	s.db.ConnPool, s.db.Statement.ConnPool = pool, pool
	return timer
}

// take answers the hold of the last timed deletion since the previous take.
func (h *holdTimer) take() (time.Duration, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.held) == 0 {
		return 0, false
	}
	last := h.held[len(h.held)-1]
	h.held = nil
	return last, true
}

type timedPool struct {
	gorm.ConnPool
	timer *holdTimer
}

func (p *timedPool) BeginTx(ctx context.Context, options *sql.TxOptions) (gorm.ConnPool, error) {
	beginner, ok := p.ConnPool.(gorm.ConnPoolBeginner)
	if !ok {
		return nil, gorm.ErrInvalidTransaction
	}
	tx, err := beginner.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	committer, ok := tx.(gorm.TxCommitter)
	if !ok {
		return nil, gorm.ErrInvalidTransaction
	}
	return &timedTx{ConnPool: tx, committer: committer, timer: p.timer, began: time.Now()}, nil
}

type timedTx struct {
	gorm.ConnPool
	committer gorm.TxCommitter
	timer     *holdTimer
	began     time.Time
	deletes   atomic.Bool
}

func (t *timedTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if strings.HasPrefix(query, "DELETE FROM `models`") {
		t.deletes.Store(true)
	}
	return t.ConnPool.ExecContext(ctx, query, args...)
}

func (t *timedTx) Commit() error {
	err := t.committer.Commit()
	if t.deletes.Load() {
		t.timer.mu.Lock()
		t.timer.held = append(t.timer.held, time.Since(t.began))
		t.timer.mu.Unlock()
	}
	return err
}

func (t *timedTx) Rollback() error { return t.committer.Rollback() }

// batchDeleteStatements is how many statements DeleteModels runs for a batch
// of models that each have file rows and a stopped deployment.
const batchDeleteStatements = 18

// The write lock's hold time is what the scale test measures, and a loaded
// machine stretches it; what makes it short is that the batch runs the same
// statements however many models it deletes. Deleting 20 models and deleting
// 200, each with file rows and a stopped deployment, runs the same number of
// statements.
//
//	go test ./internal/server/store/ -run TestDeleteModelsRunsAsManyStatementsForAnyBatchSize -count=1 -v
func TestDeleteModelsRunsAsManyStatementsForAnyBatchSize(t *testing.T) {
	s := newTestStore(t)
	t.Cleanup(func() { _ = s.Close() })
	seed := func(prefix string, n int) []uint {
		ids := make([]uint, 0, n)
		for i := range n {
			name := fmt.Sprintf("%s-%d", prefix, i)
			m, err := s.UpsertModel(&Model{Source: "huggingface", SourceID: "org/" + name, Revision: "main", Name: name})
			if err != nil {
				t.Fatal(err)
			}
			for node := range 2 {
				if err := s.DB().Create(&ModelFile{ModelID: m.ID, NodeID: uint(node + 1), StorageID: 1, Path: fmt.Sprintf("/m/%s/%d", name, node), State: proto.MFPresent}).Error; err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.CreateDeployment(&Deployment{Name: "stopped-" + name, ServedName: "stopped-" + name, ModelID: m.ID, State: DeployStopped}); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, m.ID)
		}
		return ids
	}
	small, large := seed("small", 20), seed("large", 200)
	var statements atomic.Int64
	count := func(*gorm.DB) { statements.Add(1) }
	cb := s.DB().Callback()
	const hook = "test:count_statements"
	for _, register := range []func() error{
		func() error { return cb.Query().After("gorm:query").Register(hook, count) },
		func() error { return cb.Create().After("gorm:create").Register(hook, count) },
		func() error { return cb.Update().After("gorm:update").Register(hook, count) },
		func() error { return cb.Delete().After("gorm:delete").Register(hook, count) },
		func() error { return cb.Row().After("gorm:row").Register(hook, count) },
		func() error { return cb.Raw().After("gorm:raw").Register(hook, count) },
	} {
		if err := register(); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = cb.Query().Remove(hook)
		_ = cb.Create().Remove(hook)
		_ = cb.Update().Remove(hook)
		_ = cb.Delete().Remove(hook)
		_ = cb.Row().Remove(hook)
		_ = cb.Raw().Remove(hook)
	})
	run := func(ids []uint) int64 {
		t.Helper()
		statements.Store(0)
		out, err := s.DeleteModels(ids, true, PlatformProcess)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range out {
			if o.Err != nil {
				t.Fatalf("model %d: %v", o.ID, o.Err)
			}
		}
		return statements.Load()
	}
	few, many := run(small), run(large)
	t.Logf("20 models: %d statements; 200 models: %d statements", few, many)
	if few != many {
		t.Fatalf("deleting 200 models ran %d statements and deleting 20 ran %d: some statement runs per model", many, few)
	}
	// The statements of a batch, counted: the models, their deployments with
	// instance counts, their pending cache deletions (5 reads), then the
	// deployments' names, instances and grants (3 reads), the deleted
	// deployments' names (a delete of any older row under the same ids and
	// an insert in the deployments' tenant: an upsert from a tenant handle
	// must name tenant_id in its conflict target, which the id key does not,
	// ADR 0099) and a delete per table (8). One more is
	// a constant cost on every batch, so it is a change to look at too.
	if many > batchDeleteStatements {
		t.Fatalf("a batch ran %d statements, more than the %d it is known to run", many, batchDeleteStatements)
	}
}
