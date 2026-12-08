package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"testing"
)

// A placement's error tells a commit whose outcome is unknown from a failure
// that wrote nothing: only a failure after every write went through that says
// nothing about the leader's answer (a lost connection or leader, a deadline
// while the answer was awaited) may have committed. A refusal of the
// scheduling generation, or any failure before the writes went through,
// wrote nothing (GWKS-785).
//
//	go test ./internal/server/store -count=1 -run '^TestAPlacementsCommitOutcomeIsUnknownOnlyAfterItsWrites$'
func TestAPlacementsCommitOutcomeIsUnknownOnlyAfterItsWrites(t *testing.T) {
	stopUnknown := fmt.Errorf("%w: %w", ErrStopWriteOutcomeUnknown, driver.ErrBadConn)
	for _, c := range []struct {
		name    string
		err     error
		written bool
		unknown bool
	}{
		{"committed", nil, true, false},
		{"lost connection at commit", driver.ErrBadConn, true, true},
		{"deadline at commit", context.DeadlineExceeded, true, true},
		{"cut stream at commit", io.ErrUnexpectedEOF, true, true},
		{"stopping member's commit", stopUnknown, true, true},
		{"stale after the writes", ErrStaleSchedulingGeneration, true, false},
		{"database's own answer at commit", errors.New("constraint failed"), true, false},
		{"stale before the writes", ErrStaleSchedulingGeneration, false, false},
		{"lost connection before the writes", driver.ErrBadConn, false, false},
		{"deadline before the writes", context.DeadlineExceeded, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := placementCommitError(c.err, c.written)
			if errors.Is(got, ErrPlacementOutcomeUnknown) != c.unknown {
				t.Fatalf("placementCommitError(%v, written=%v) = %v, want outcome unknown %v", c.err, c.written, got, c.unknown)
			}
			if c.err != nil && !errors.Is(got, c.err) {
				t.Fatalf("placementCommitError(%v) = %v, lost the database's error", c.err, got)
			}
			if c.err == nil && got != nil {
				t.Fatalf("a committed placement failed: %v", got)
			}
		})
	}
}
