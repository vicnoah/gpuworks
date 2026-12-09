//go:build linux && dqlite && hamatrix

package cli

import (
	"strings"
	"testing"
	"time"
)

//	go test -tags=dqlite,nosqlite3,hamatrix ./internal/server/cli -count=1 -run '^TestK1Progress'

// reads answers each call with the next read, the last one from then on.
func reads(rs ...[3]string) func() (string, string, string) {
	i := 0
	return func() (string, string, string) {
		r := rs[min(i, len(rs)-1)]
		i++
		return r[0], r[1], r[2]
	}
}

func goesOn() bool { return false }

// An evaluation whose progress stays empty (it is omitted until there is
// one) ends on the bound: the empty first read counts as the first progress.
func TestK1ProgressThatStaysEmptyEndsOnTheBound(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		_, err := progressMoves(goesOn, reads([3]string{"running", "", ""}), 50*time.Millisecond, 5*time.Millisecond)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "has not moved") {
			t.Fatalf("err = %v, want the progress not moving", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an evaluation whose progress stays empty was waited on past the bound")
	}
}

// Progress that moves from empty to a value is a move.
func TestK1ProgressMovesFromEmpty(t *testing.T) {
	moved, err := progressMoves(goesOn, reads([3]string{"running", "", ""}, [3]string{"running", "", "3/100"}), time.Second, time.Millisecond)
	if err != nil || moved == nil || moved.first != "" || moved.progress != "3/100" {
		t.Fatalf("moved %+v, err %v, want a move from empty to 3/100", moved, err)
	}
}

// A failed read is read again; the first progress comes from a read that
// got one.
func TestK1ProgressAfterAFailedRead(t *testing.T) {
	moved, err := progressMoves(goesOn, reads([3]string{"", "timeout", ""}, [3]string{"running", "", "1/100"}, [3]string{"running", "", "2/100"}), time.Second, time.Millisecond)
	if err != nil || moved == nil || moved.first != "1/100" || moved.progress != "2/100" {
		t.Fatalf("moved %+v, err %v, want a move from 1/100 to 2/100", moved, err)
	}
}

// The term ending while the progress is waited on hands the row to the
// ended branch; an evaluation that is not running fails it.
func TestK1ProgressEndsWithTheTermOrTheRun(t *testing.T) {
	n := 0
	endsOnThird := func() bool { n++; return n >= 3 }
	if moved, err := progressMoves(endsOnThird, reads([3]string{"running", "", "1/100"}), time.Second, time.Millisecond); moved != nil || err != nil {
		t.Fatalf("the term ended: moved %+v, err %v, want neither", moved, err)
	}
	if _, err := progressMoves(goesOn, reads([3]string{"failed", "BENCHMARK_SERVER_RESTARTED", "1/100"}), time.Second, time.Millisecond); err == nil {
		t.Fatal("a failed evaluation while the term goes on passed")
	}
}
