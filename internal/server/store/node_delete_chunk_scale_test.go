package store

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/bus"
)

// A chunk of a node sweep holds the store's single writer for one
// transaction within the 100 ms target (ADR 0138 decision 3): on the
// 1000-node fleet of TestNodeDeleteScale (cards, model copies, image
// versions, storage rows and episodes per node; 3000 instances on the nodes
// that stay), three chunks of NodeReapChunk nodes are deleted, one a round,
// while heartbeats of eight nodes keep writing, and every round is judged as
// TestDeleteModelsAtTheLimitHoldsTheWriterBriefly judges a batch:
//
//   - the chunk's transaction holds the writer at most 100 ms, measured on
//     the transaction from BEGIN to COMMIT (timeNodeDeletes);
//   - no heartbeat written during the chunk takes longer than the target
//     plus what a heartbeat takes with no deletion running.
//
// It is the gate of NodeReapChunk: a larger chunk that fails it is too
// large. It measures wall time on a database file, so it runs on request on
// an idle host (docs/dev/testing.md, 负载用例):
//
//	GPUWORKS_TEST_PERF=1 go test -tags tenantguard -count=1 -v -run '^TestDeleteNodesChunkHoldsTheWriterBriefly$' ./internal/server/store/
//
// Under the race detector the rounds are logged and not judged.
// TestDeleteNodesRunsNoStatementPerNode holds what keeps the hold short in
// the default suite.
func TestDeleteNodesChunkHoldsTheWriterBriefly(t *testing.T) {
	if os.Getenv("GPUWORKS_TEST_PERF") != "1" {
		t.Skip("write-lock hold on a database file; set GPUWORKS_TEST_PERF=1 on an idle host to run (full command in the test's doc comment)")
	}
	const (
		fleet  = 1000
		rounds = 3
		beats  = 8
		target = 100 * time.Millisecond
	)
	s, err := Open(filepath.Join(t.TempDir(), "gpuworks.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	nodes := seedNodeDeleteFleet(t, s, fleet, rounds*NodeReapChunk)
	beating := nodes[:beats]
	holds := timeNodeDeletes(s)

	// heartbeats writes the heartbeats of the beating nodes, batched as the
	// fleet batches them per tick, until stop closes, and answers the
	// slowest and how many.
	heartbeats := func(stop <-chan struct{}) func() (time.Duration, int) {
		var mu sync.Mutex
		var slowest time.Duration
		var count int
		var failed error
		var wg sync.WaitGroup
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				seen := make(map[string]time.Time, beats)
				for _, n := range beating {
					seen[n.UUID] = time.Now().UTC()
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
		})
		return func() (time.Duration, int) {
			wg.Wait()
			mu.Lock()
			defer mu.Unlock()
			if failed != nil {
				t.Errorf("heartbeat: %v", failed)
			}
			return slowest, count
		}
	}

	for r := range rounds {
		chunk := nodes[fleet-(r+1)*NodeReapChunk : fleet-r*NodeReapChunk]
		stop := make(chan struct{})
		alone := heartbeats(stop)
		time.Sleep(200 * time.Millisecond)
		close(stop)
		baseline, _ := alone()

		stop = make(chan struct{})
		during := heartbeats(stop)
		time.Sleep(20 * time.Millisecond) // heartbeats are flowing before the chunk starts
		results, err := s.DeleteNodes(uuidsOf(chunk))
		time.Sleep(20 * time.Millisecond) // and keep flowing after it
		close(stop)
		slowest, count := during()
		if err != nil {
			t.Fatal(err)
		}
		for _, res := range results {
			if res.Err != nil {
				t.Fatalf("round %d: node %s: %v", r+1, res.UUID, res.Err)
			}
		}
		held := holds.take()
		if len(held) != 1 {
			t.Fatalf("round %d: %d transactions deleted the chunk, want one", r+1, len(held))
		}
		budget := target + baseline
		t.Logf("round %d: a chunk of %d nodes held the writer %v (target %v); %d heartbeats alongside, slowest %v (budget %v: the target plus %v, the slowest heartbeat alone); race=%v",
			r+1, len(chunk), held[0], target, count, slowest, budget, baseline, raceDetectorEnabled)
		if count == 0 {
			t.Fatalf("round %d: no heartbeat was written alongside the chunk", r+1)
		}
		if raceDetectorEnabled {
			continue
		}
		if held[0] > target {
			t.Errorf("round %d: the chunk held the writer %v, over the %v target", r+1, held[0], target)
		}
		if slowest > budget {
			t.Errorf("round %d: a heartbeat took %v alongside the chunk, over %v", r+1, slowest, budget)
		}
	}
}
