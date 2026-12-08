//go:build linux && dqlite

package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/canonical/go-dqlite/v3/client"
)

// dqliteClientEnv declares which go-dqlite client the test binary links
// (ADR 0080, decision 6). Unset, the tests expect the patched client that a
// build with the cluster runtime links; "upstream" declares the unmodified
// release this repository's go.mod requires, and the tests that need the
// patch skip with patchedDqliteClientSkip instead of failing.
const dqliteClientEnv = "GPUWORKS_DQLITE_CLIENT"

// patchedDqliteClientSkip is the reason of every such skip. A build that
// links the patched client fails a run whose log carries it.
const patchedDqliteClientSkip = "needs the patched go-dqlite client (an in-flight call ends on cancellation; a canceled or timed-out call is not driver.ErrBadConn), which a build with the cluster runtime links; " +
	dqliteClientEnv + "=upstream declares the unmodified client this repository requires"

// dqliteClientProbeWait is how long a canceled call may stay blocked before
// the probe calls the client unmodified. The patched client returns at once.
const dqliteClientProbeWait = time.Second

var linkedDqliteClient struct {
	once    sync.Once
	patched bool
	err     error
}

// requirePatchedDqliteClient fails a test that needs the patched client when
// the unmodified one is linked, whatever GPUWORKS_TEST_STRICT says, unless
// GPUWORKS_DQLITE_CLIENT=upstream declares it; then the test skips.
func requirePatchedDqliteClient(t testing.TB) {
	t.Helper()
	declared, err := declaredDqliteClient()
	if err != nil {
		t.Fatal(err)
	}
	linkedDqliteClient.once.Do(func() {
		linkedDqliteClient.patched, linkedDqliteClient.err = probeDqliteClient(dqliteClientProbeWait, new(atomic.Int32))
	})
	if linkedDqliteClient.err != nil {
		t.Fatalf("go-dqlite client probe: %v", linkedDqliteClient.err)
	}
	if linkedDqliteClient.patched {
		return
	}
	if declared == "upstream" {
		t.Skip(patchedDqliteClientSkip)
	}
	t.Fatalf("this build links the unmodified go-dqlite client, and the test %s", patchedDqliteClientSkip)
}

func declaredDqliteClient() (string, error) {
	switch declared := os.Getenv(dqliteClientEnv); declared {
	case "", "upstream":
		return declared, nil
	default:
		return "", fmt.Errorf("%s=%q: the only value is upstream", dqliteClientEnv, declared)
	}
}

// probeDqliteClient tells the patched go-dqlite client from the unmodified
// one without a database process: a Leader call goes to a peer that reads
// the handshake and the request and never answers, and its context, which
// has no deadline, is canceled. The patched client closes the wire and
// returns context.Canceled; the unmodified one only bounds a call by a
// deadline, so the call stays blocked until the probe closes the pipe after
// wait. running counts the goroutines the probe starts that have not ended;
// each leaves it before its last signal, which the probe waits for on every
// path, so it is back to its start value when the probe returns.
func probeDqliteClient(wait time.Duration, running *atomic.Int32) (patched bool, err error) {
	wire, peer := net.Pipe()
	request := make(chan error, 1)
	drained := make(chan struct{})
	running.Add(1)
	go func() {
		defer func() {
			running.Add(-1)
			close(drained)
		}()
		// The 8-byte handshake, then the 8-byte header of the request.
		_, err := io.ReadFull(peer, make([]byte, 16))
		request <- err
		_, _ = io.Copy(io.Discard, peer)
	}()
	// Runs last: whatever else failed, the peer's reader ends.
	defer func() {
		_ = wire.Close()
		_ = peer.Close()
		<-drained
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dial := func(context.Context, string) (net.Conn, error) { return wire, nil }
	connection, err := client.New(ctx, "probe", client.WithDialFunc(dial))
	if err != nil {
		return false, err
	}
	defer connection.Close()
	result := make(chan error, 1)
	running.Add(1)
	go func() {
		_, err := connection.Leader(ctx)
		running.Add(-1)
		result <- err
	}()
	select {
	case err := <-request:
		if err != nil {
			_ = wire.Close()
			<-result
			return false, fmt.Errorf("the peer did not receive the request: %w", err)
		}
	case <-time.After(5 * time.Second):
		_ = wire.Close()
		<-result
		return false, errors.New("the peer did not receive the request within 5s")
	}
	cancel()
	select {
	case err := <-result:
		if errors.Is(err, context.Canceled) {
			return true, nil
		}
		return false, fmt.Errorf("a canceled call ended without context.Canceled: %v", err)
	case <-time.After(wait):
		// Unblock the call. The unmodified client left it waiting for a
		// reply and reports the closed pipe; the patched one, only slow
		// here, still reports the cancellation. wait bounds the test, it
		// does not decide the verdict.
		_ = wire.Close()
		return errors.Is(<-result, context.Canceled), nil
	}
}

// TestDqliteClientCapabilityProbe checks the probe needs no database process,
// reaches a verdict in bounded time with none of its goroutines left running,
// and finds the client GPUWORKS_DQLITE_CLIENT declares: upstream under this
// repository's go.mod (make test-dqlite-client), patched when unset. Run as
//
//	GPUWORKS_DQLITE_CLIENT=upstream CGO_ENABLED=0 go test -tags dqlite,nosqlite3 -count=1 -run '^TestDqliteClientCapabilityProbe$' ./internal/server/cluster/
func TestDqliteClientCapabilityProbe(t *testing.T) {
	declared, err := declaredDqliteClient()
	if err != nil {
		t.Fatal(err)
	}
	// Only the probe's own goroutines count: a process-wide count also sees
	// whatever an earlier test in the package left winding down.
	var running atomic.Int32
	start := time.Now()
	patched, err := probeDqliteClient(dqliteClientProbeWait, &running)
	elapsed := time.Since(start)
	if left := running.Load(); left != 0 {
		t.Fatalf("probe returned with %d of its goroutines still running", left)
	}
	if err != nil {
		t.Fatalf("probe failed after %v: %v", elapsed, err)
	}
	if limit := dqliteClientProbeWait + 2*time.Second; elapsed > limit {
		t.Fatalf("probe took %v, over %v", elapsed, limit)
	}
	switch {
	case declared == "upstream" && patched:
		t.Fatalf("%s=upstream, but this build links the patched go-dqlite client: stop declaring upstream where the patched client is linked, and update the tests' gate and its documentation (ADR 0080, decision 6)", dqliteClientEnv)
	case declared == "" && !patched:
		t.Fatalf("this build links the unmodified go-dqlite client; the tests that need the patched one fail here (set %s=upstream to skip them, as make test-dqlite-engine does)", dqliteClientEnv)
	}
	t.Logf("go-dqlite client: patched=%v, verdict in %v", patched, elapsed.Round(time.Millisecond))
}
