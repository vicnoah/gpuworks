package planning

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// The armed read of the fleet's work at the scale the platform targets
// (1000 nodes, 3000 instances), as a holder module and the work watch read
// it: Host.NodeFleetWork with the controller's rule, through one shared
// store.RecoveryCounts. The fleet has 600 deployments, one of them large
// (600 instances over 600 nodes) with a replica that spent its retry budget
// and stays failed, and about one deployment in seven with a failed leader.
//
// A simulated minute is 30 reads, one per store.NodeWorkFloor, each after
// churn: status writes to instances of random deployments. A second minute
// writes an instance of the large deployment before every read too, the
// worst case for it. Each read is timed and its SQL statements counted, next
// to the unarmed read (no recovery: the fleet query master runs) over the
// same database. The bounds asserted are on what is read and decoded, not on
// time: an unchanged read counts no deployment again and runs at most two
// recovery statements; a read after churn counts again only the deployments
// written; and the allocation budgets below, measured on this fixture.
// It is a load case, gated like the fleet perf cases:
//
//	GPUWORKS_TEST_PERF=1 go test -count=1 ./internal/server/planning -run 'TestTheArmedFleetReadAtScale$' -v
func TestTheArmedFleetReadAtScale(t *testing.T) {
	if os.Getenv("GPUWORKS_TEST_PERF") != "1" {
		t.Skip("load case; set GPUWORKS_TEST_PERF=1 to run")
	}
	st := foreignStore(t)
	db := st.DB()
	const nodes, deployments, instances, large = 1000, 600, 3000, 600
	rng := rand.New(rand.NewPCG(20261203, 3))
	// The fixture's rows were written before the churn's writes, as every
	// row is in production (updated_at is the write's own time): a fixture
	// dated after now would hide the churn from MAX(updated_at).
	base := time.Now().UTC().Add(-24 * time.Hour)

	if err := db.Transaction(func(tx *gorm.DB) error {
		for i := 1; i <= nodes; i++ {
			if err := tx.Exec("INSERT INTO nodes (id, uuid, gpu_count, created_at, updated_at) VALUES (?, ?, 8, ?, ?)", i, fmt.Sprintf("scale-node-%d", i), base, base).Error; err != nil {
				return err
			}
		}
		perDeployment := make([]int, deployments+1)
		perDeployment[1] = large
		for i := 0; i < instances-large; i++ {
			perDeployment[2+i%(deployments-1)]++
		}
		seq := 0
		for d := 1; d <= deployments; d++ {
			var listed []uint
			for k := 0; k < perDeployment[d]; k++ {
				listed = append(listed, uint((seq+k)%nodes+1))
			}
			raw, _ := json.Marshal(listed)
			state := store.DeployActive
			if d%5 == 0 {
				state = store.DeployStopped
			}
			dep := &store.Deployment{ID: uint(d), Name: fmt.Sprintf("scale-dep-%d", d), NodeID: listed[0], NodeIDs: string(raw), Replicas: perDeployment[d], State: state}
			if err := tx.Create(dep).Error; err != nil {
				return err
			}
			key := poolKey(dep)
			record := NewScheduleRecord(LaunchPlan{}, false, nil, &UnitRecord{Key: key}).Encode()
			failedHere := d != 1 && d%7 == 0
			for k := 0; k < perDeployment[d]; k++ {
				seq++
				created := base.Add(time.Duration(seq) * time.Second)
				inst := store.Instance{UUID: fmt.Sprintf("scale-inst-%d", seq), DeploymentID: dep.ID, NodeID: listed[k], State: proto.InstRunning,
					ScheduleExpl: record, CreatedAt: created, UpdatedAt: created}
				if (d == 1 && k < UnitAttempts) || (failedHere && k == 0) {
					// It fails after every launch of its key, so no later
					// launch replaced it (Unrecovered).
					failed := base.Add(time.Duration(instances+seq) * time.Second)
					inst.State, inst.FailedAt, inst.UpdatedAt = proto.InstFailed, &failed, failed
				}
				if err := tx.Create(&inst).Error; err != nil {
					return err
				}
			}
		}
		return tx.Exec("ANALYZE").Error
	}); err != nil {
		t.Fatal(err)
	}

	var statements atomic.Int64
	var recovering atomic.Bool
	if err := db.Callback().Row().After("gorm:row").Register("scale:count", func(tx *gorm.DB) {
		if recovering.Load() {
			statements.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	recounted := 0
	budget := UnitAttempts
	recovery := store.NewRecoveryCounts(store.RecoveryRule{
		Count: func(rows store.RecoveryRows, attempts int) map[uint]int {
			recounted += len(rows.Deployments)
			return RecoverableByNode(rows, attempts)
		},
		Attempts: func() int { return budget },
	}, time.Hour)
	ctx := context.Background()
	type read struct {
		took       time.Duration
		statements int64
		recounted  int
		recover    int
		allocs     uint64
		bytes      uint64
	}
	readOnce := func(rec *store.RecoveryCounts) read {
		t.Helper()
		recounted = 0
		statements.Store(0)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		recovering.Store(true)
		start := time.Now()
		fleet, err := st.NodeFleetWork(ctx, rec)
		took := time.Since(start)
		recovering.Store(false)
		runtime.ReadMemStats(&after)
		if err != nil || len(fleet) != nodes {
			t.Fatalf("fleet = %d nodes, %v", len(fleet), err)
		}
		total := 0
		for _, w := range fleet {
			total += w.RecoverableInstances
		}
		return read{took: took, statements: statements.Load(), recounted: recounted, recover: total,
			allocs: after.Mallocs - before.Mallocs, bytes: after.TotalAlloc - before.TotalAlloc}
	}
	report := func(name string, r read) string {
		return fmt.Sprintf("%s: %s, %d statements, %d deployments counted, %d allocs, %.1f KiB", name, r.took, r.statements, r.recounted, r.allocs, float64(r.bytes)/1024)
	}

	cold := readOnce(recovery)
	withFailure := 0
	for d := 2; d <= deployments; d++ {
		if d%7 == 0 && d%5 != 0 {
			withFailure++
		}
	}
	// Every deployment with a failed leader is counted once, the large one
	// too; its spent replica is not recoverable, every other failure is.
	if cold.recounted != withFailure+1 || cold.recover != withFailure {
		t.Fatalf("cold read: counted %d deployments and %d recoverable, want %d and %d", cold.recounted, cold.recover, withFailure+1, withFailure)
	}
	t.Log(report("cold armed read (every failed-leader deployment counted)", cold))
	warm := readOnce(recovery)
	if warm.recounted != 0 || warm.statements > 3 {
		t.Fatalf("unchanged read: counted %d deployments again, %d statements", warm.recounted, warm.statements)
	}
	t.Log(report("(a) armed read, every count kept", warm))
	unarmed := readOnce(nil)
	t.Log(report("unarmed read (master's fleet query)", unarmed))
	// (b) The retry budget moves every version: every failed-leader
	// deployment, the large one included, is read and counted again.
	budget = UnitAttempts + 1
	all := readOnce(recovery)
	budget = UnitAttempts
	if all.recounted != withFailure+1 {
		t.Fatalf("a budget change counted %d deployments again, want %d", all.recounted, withFailure+1)
	}
	t.Log(report("(b) armed read, every failed-leader deployment recounted", all))
	readOnce(recovery) // back to the default budget, all counted again

	// Budgets, measured on this fixture on 2026-12-03 and given about twice
	// the room: a read that keeps every count ran 3 statements and allocated
	// 0.54 MiB more than the unarmed read (6.28 MiB against 5.74 MiB); a
	// read that counts all 69 failed-leader deployments again ran 5
	// statements and allocated 17.2 MiB. They bound what is read and
	// decoded, which does not depend on the machine's load; time does, and
	// is only logged.
	if warm.statements > 3 || warm.bytes > unarmed.bytes+1<<20 {
		t.Fatalf("a read that keeps every count ran %d statements and allocated %d bytes, the unarmed read %d (budget 3 statements, unarmed + 1 MiB)", warm.statements, warm.bytes, unarmed.bytes)
	}
	if all.statements > 5 || all.bytes > 32<<20 {
		t.Fatalf("a read that counts every deployment again ran %d statements and allocated %d bytes (budget 5 statements, 32 MiB)", all.statements, all.bytes)
	}

	running := func(d int) string {
		var uuid string
		if err := db.Raw("SELECT uuid FROM instances WHERE deployment_id = ? AND state IN (?, ?) ORDER BY id LIMIT 1 OFFSET ?",
			d, proto.InstRunning, proto.InstStarting, rng.IntN(3)).Scan(&uuid).Error; err != nil {
			t.Fatal(err)
		}
		return uuid
	}
	minute := func(name string, writesPerRead int, alsoLarge bool) {
		t.Helper()
		var armed, unarmed time.Duration
		var stmts, plain int64
		counted, maxCounted := 0, 0
		for tick := 0; tick < 30; tick++ {
			touched := map[int]bool{}
			for w := 0; w < writesPerRead; w++ {
				d := 2 + rng.IntN(deployments-1)
				if uuid := running(d); uuid != "" {
					touched[d] = true
					state := proto.InstStarting
					if rng.IntN(2) == 0 {
						state = proto.InstRunning
					}
					if err := st.SetInstanceState(uuid, state, "churn"); err != nil {
						t.Fatal(err)
					}
				}
			}
			if alsoLarge {
				touched[1] = true
				if err := st.SetInstanceState(running(1), proto.InstRunning, "observed"); err != nil {
					t.Fatal(err)
				}
			}
			moved := 0
			for d := range touched {
				if d == 1 || (d%7 == 0 && d%5 != 0) {
					moved++
				}
			}
			r := readOnce(recovery)
			// Exactly the written deployments that have a failed leader
			// are counted again: a write moves its deployment's version,
			// and nothing else moves.
			if r.recounted != moved {
				t.Fatalf("%s: tick %d counted %d deployments again, want the %d written ones with a failed leader", name, tick, r.recounted, moved)
			}
			if r.recover != withFailure {
				t.Fatalf("%s: tick %d reads %d recoverable, want %d", name, tick, r.recover, withFailure)
			}
			u := readOnce(nil)
			armed += r.took
			unarmed += u.took
			stmts += r.statements
			plain += u.statements
			counted += r.recounted
			maxCounted = max(maxCounted, r.recounted)
		}
		t.Logf("%s: per minute (30 reads) armed %s, %d statements, %d deployments counted again (at most %d in one read); unarmed %s, %d statements",
			name, armed, stmts, counted, maxCounted, unarmed, plain)
	}
	minute("churn of 20 status writes per read", 20, false)
	minute("the same churn plus a write to the large deployment before every read", 20, true)
}
