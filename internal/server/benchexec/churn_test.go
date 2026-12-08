package benchexec

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
)

// With nothing queued, instance churn costs the admission loop one count per
// coalesced wake and no other read of the runs (ADR 0124, verification): the
// loop subscribes to instance changes to admit runs a target change unblocks,
// so on a fleet churning instances an empty queue must stay this cheap.
func TestInstanceChurnWithAnEmptyQueueReadsOnlyTheCount(t *testing.T) {
	f := newTermFixture(t)
	var counts, reads atomic.Int64
	db := f.st.DB()
	if err := db.Callback().Query().After("gorm:query").Register("test:benchmark-run-reads", func(tx *gorm.DB) {
		if tx.Statement.Table != "benchmark_runs" {
			return
		}
		if strings.Contains(strings.ToLower(tx.Statement.SQL.String()), "count(") {
			counts.Add(1)
		} else {
			reads.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove("test:benchmark-run-reads") })

	end := f.startTerm()
	defer end()
	// The term's start reads what it executes; churn begins after it.
	eventually(t, "the term's start", func() bool { return f.exec.currentTerm() != nil && counts.Load() > 0 })
	time.Sleep(2 * coalesce)
	counts.Store(0)
	reads.Store(0)

	const events = 200
	for i := range events {
		f.bus.PublishChange("instance", fmt.Sprintf("churn-%d", i), "updated")
	}
	eventually(t, "a wake after the churn", func() bool { return counts.Load() > 0 })
	time.Sleep(2 * coalesce)
	if n := reads.Load(); n != 0 {
		t.Fatalf("instance churn with an empty queue read the runs %d time(s) beyond the count", n)
	}
	if n := counts.Load(); n > 4 {
		t.Fatalf("%d instance events cost %d counts; the wakes are not coalesced", events, n)
	}
}
