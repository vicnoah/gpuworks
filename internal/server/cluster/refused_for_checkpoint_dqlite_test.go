//go:build linux && dqlite

package cluster

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	dqlitedriver "github.com/canonical/go-dqlite/v3/driver"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// RefusedForCheckpoint recognises the refusal on one chain of causes only:
// the coded error past the limit and the gateway's own answer, wrapped or
// not; never another busy answer, and never a joined error such as a wait
// its context ended.
//
// GPUWORKS_TEST_STRICT=1 CGO_ENABLED=0 go test -tags dqlite,nosqlite3 -run 'TestRefusedForCheckpoint' ./internal/server/cluster/
func TestRefusedForCheckpoint(t *testing.T) {
	refusal := dqlitedriver.Error{Code: checkpointRefusalCode, Message: checkpointRefusalMessage}
	coded := checkpointBusyError("COMMIT", 1500*time.Millisecond, 7, refusal)
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"the gateway's refusal", refusal, true},
		{"the gateway's refusal wrapped", fmt.Errorf("grant: %w", refusal), true},
		{"the coded error past the limit", coded, true},
		{"the coded error wrapped twice", fmt.Errorf("a: %w", fmt.Errorf("b: %w", coded)), true},
		{"another busy answer", dqlitedriver.Error{Code: dqlitedriver.ErrBusy, Message: "database is locked"}, false},
		{"the refusal text with another code", dqlitedriver.Error{Code: 1, Message: checkpointRefusalMessage}, false},
		{"another product code", messages.WrapProductError(messages.ErrorClusterDatabaseLocalWriteFailed, "x", nil, errors.New("disk full")), false},
		{"a wait its deadline ended", fmt.Errorf("%w (the database leader was refusing COMMIT for a checkpoint: %w)", context.DeadlineExceeded, refusal), false},
		{"a wait its cancellation ended", fmt.Errorf("%w (the database leader was refusing COMMIT for a checkpoint: %w)", context.Canceled, refusal), false},
		{"joined with another cause", errors.Join(refusal, errors.New("other")), false},
		{"a plain error", errors.New("checkpoint in progress"), false},
	}
	for _, c := range cases {
		if got := RefusedForCheckpoint(c.err); got != c.want {
			t.Errorf("%s: RefusedForCheckpoint = %v, want %v", c.name, got, c.want)
		}
	}
}
