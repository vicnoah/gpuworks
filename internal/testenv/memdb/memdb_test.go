package memdb

import (
	"strings"
	"testing"
)

// The same name in the same test is the same database; another name, another
// test (a subtest included) or another run of the test is not.
func TestDSNIsStableWithinARunAndUniqueAcrossRuns(t *testing.T) {
	a := DSN(t, "store")
	if again := DSN(t, "store"); again != a {
		t.Fatalf("same name in the same test: %q then %q", a, again)
	}
	if other := DSN(t, "other"); other == a {
		t.Fatalf("another name gave the same database %q", a)
	}
	if own := DSN(t, ""); own == a || !strings.HasPrefix(own, "file:TestDSNIsStableWithinARunAndUniqueAcrossRuns~") {
		t.Fatalf("the test's own name gave %q", own)
	}
	var inSubtest string
	t.Run("sub/test", func(t *testing.T) {
		inSubtest = DSN(t, "store")
		if own := DSN(t, ""); strings.ContainsAny(strings.TrimPrefix(strings.SplitN(own, "?", 2)[0], "file:"), "/ ") {
			t.Errorf("a subtest's own name keeps a separator: %q", own)
		}
	})
	if inSubtest == a {
		t.Fatalf("a subtest shares its parent's database %q", a)
	}
	if !strings.HasSuffix(a, "?mode=memory&cache=shared") {
		t.Fatalf("DSN %q is not a shared-cache in-memory database", a)
	}
}

// What -count=2 does: the same test runs again in the same process. The
// second run must not get the first run's database.
func TestDSNDiffersBetweenRunsOfTheSameTest(t *testing.T) {
	var runs []string
	for range 2 {
		t.Run("run", func(t *testing.T) { runs = append(runs, DSN(t, "store")) })
	}
	if runs[0] == runs[1] {
		t.Fatalf("two runs of one test share %q", runs[0])
	}
}
