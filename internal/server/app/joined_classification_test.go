//go:build linux && dqlite

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dqlitedriver "github.com/canonical/go-dqlite/v3/driver"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/cluster"
	"gpuworks.ai/gpuworks/internal/server/store"
)

type classifiedJoinedSession struct {
	classify func(context.Context, *bus.Bus) (*store.Store, bool, error)
	calls    atomic.Int32
	closes   atomic.Int32
}

func (s *classifiedJoinedSession) OpenClassifiedStore(ctx context.Context, b *bus.Bus) (*store.Store, bool, error) {
	s.calls.Add(1)
	return s.classify(ctx, b)
}

func (s *classifiedJoinedSession) Close() error { s.closes.Add(1); return nil }

// These classification fixtures have no native quorum reader. The formal
// material router may retain its facts endpoint, but it must stay unavailable.
func (s *classifiedJoinedSession) ReadLocalQuorumFactsForCluster(ctx context.Context, _ store.ClusterIdentity, _ string) (bool, store.MaintenancePhaseState, []store.ClusterAdmission, cluster.QuorumProof, error) {
	err := ctx.Err()
	if err == nil {
		err = errors.New("classification fixture has no native quorum facts")
	}
	return false, store.MaintenancePhaseState{}, nil, cluster.QuorumProof{}, err
}

func joinedClassificationApp(t *testing.T, s joinedRaftSession) *App {
	t.Helper()
	gate := newBusinessHandlerGate()
	gate.requireMaterialEligibility()
	return &App{cfg: Config{Addr: "127.0.0.1:0", DataDir: t.TempDir()}, log: slog.New(slog.NewTextHandler(io.Discard, nil)), http: &http.Server{Handler: gate}, ha: &memberRuntime{}, memberState: memberState{joinedClosed: true, legacyClosed: true, joinedRaft: s, businessHTTP: gate}}
}

func assertJoinedWaitingHTTP(t *testing.T, a *App) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(3 * time.Second)
	for a.Addr() == "127.0.0.1:0" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	for _, path := range []string{"/healthz", "/api/v1/healthz", "/v1/models"} {
		response, err := client.Get("http://" + a.Addr() + path)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		want := http.StatusServiceUnavailable
		if path == "/healthz" {
			want = http.StatusOK
		}
		if response.StatusCode != want {
			t.Fatalf("%s status=%d, want=%d", path, response.StatusCode, want)
		}
	}
}

func TestJoinedClassificationHealthBeforeQuorumAndCancellationDrains(t *testing.T) {
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	s := &classifiedJoinedSession{classify: func(ctx context.Context, b *bus.Bus) (*store.Store, bool, error) {
		close(entered)
		<-ctx.Done()
		close(canceled)
		<-release
		return nil, false, ctx.Err()
	}}
	a := joinedClassificationApp(t, s)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	<-entered
	assertJoinedWaitingHTTP(t, a)
	cancel()
	<-canceled
	select {
	case err := <-done:
		t.Fatalf("Run returned before original classifier drained: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	if s.closes.Load() != 0 {
		t.Fatal("Run released original lease before classifier returned")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if a.store != nil || a.enrollment != nil {
		t.Fatal("canceled quorum wait assembled material services")
	}
	if err := a.Close(); err != nil || s.closes.Load() != 1 {
		t.Fatalf("Close=%v original session closes=%d", err, s.closes.Load())
	}
}

func TestJoinedClassificationSuccessfulTransferBeforeCancellationRetainsOwner(t *testing.T) {
	var returned *store.Store
	var originalBus *bus.Bus
	ctx, cancel := context.WithCancel(t.Context())
	s := &classifiedJoinedSession{classify: func(ctx context.Context, b *bus.Bus) (*store.Store, bool, error) {
		originalBus = b
		var err error
		returned, err = store.Open(filepath.Join(t.TempDir(), "owned.db"), b)
		if err != nil {
			return nil, false, err
		}
		cancel()
		return returned, false, nil
	}}
	a := joinedClassificationApp(t, s)
	if err := a.classifyJoinedStore(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if a.store != returned || a.store.Bus != originalBus || a.joinedRaft != s || a.legacyClosed {
		t.Fatal("successful transfer discarded original Store, Bus or session")
	}
	var one int
	if err := returned.DB().Raw("SELECT 1").Scan(&one).Error; err != nil || one != 1 {
		t.Fatalf("transferred Store prematurely closed: one=%d err=%v", one, err)
	}
	if err := a.classifyJoinedStore(t.Context()); err != nil || s.calls.Load() != 1 {
		t.Fatalf("transferred session reused: calls=%d err=%v", s.calls.Load(), err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := returned.DB().Raw("SELECT 1").Scan(&one).Error; err == nil || s.closes.Load() != 1 {
		t.Fatal("Close did not release transferred resources")
	}
}

func TestJoinedClassificationLegacyAndCurrentFrozenKeepHealthLive(t *testing.T) {
	for _, legacy := range []bool{true, false} {
		name := "current-frozen"
		if legacy {
			name = "legacy"
		}
		t.Run(name, func(t *testing.T) {
			entered := make(chan struct{})
			var st *store.Store
			s := &classifiedJoinedSession{classify: func(ctx context.Context, b *bus.Bus) (*store.Store, bool, error) {
				var err error
				st, err = store.Open(filepath.Join(t.TempDir(), "classified.db"), b)
				if err != nil {
					return nil, false, err
				}
				if err := st.DB().Exec("UPDATE maintenance_phase SET phase = 'frozen', revision = revision + 1 WHERE id = 1").Error; err != nil {
					return nil, false, err
				}
				close(entered)
				return st, legacy, nil
			}}
			a := joinedClassificationApp(t, s)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- a.Run(ctx) }()
			<-entered
			assertJoinedWaitingHTTP(t, a)
			select {
			case err := <-done:
				t.Fatalf("closed phase stopped liveness: %v", err)
			default:
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if a.store != st || a.legacyClosed != legacy || a.enrollment != nil || s.calls.Load() != 1 {
				t.Fatal("classification lost identity or initialized closed-phase materials")
			}
			if err := fencedBusinessWrite(st); !errors.Is(err, store.ErrBusinessWritesClosed) {
				t.Fatalf("classified Store admitted direct business write: %v", err)
			}
			if _, err := os.Stat(filepath.Join(a.cfg.DataDir, "material-replicas")); !os.IsNotExist(err) {
				t.Fatalf("closed phase initialized files: %v", err)
			}
			if err := a.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestJoinedClassificationInvalidSchemaPropagatesWithoutAssembly(t *testing.T) {
	invalid := store.ErrSchemaIncompatible
	s := &classifiedJoinedSession{classify: func(context.Context, *bus.Bus) (*store.Store, bool, error) {
		return nil, false, invalid
	}}
	a := joinedClassificationApp(t, s)
	if err := a.Run(t.Context()); !errors.Is(err, invalid) {
		t.Fatal(err)
	}
	if a.store != nil || a.enrollment != nil || s.calls.Load() != 1 || s.closes.Load() != 0 {
		t.Fatal("invalid schema assembled services or released original owner")
	}
	if err := a.Close(); err != nil || s.closes.Load() != 1 {
		t.Fatal(err)
	}
}

func TestJoinedClassificationCancellationPreservesJoinedCleanupError(t *testing.T) {
	cleanupErr := errors.New("material directory cleanup failed")
	entered := make(chan struct{})
	s := &classifiedJoinedSession{classify: func(ctx context.Context, _ *bus.Bus) (*store.Store, bool, error) {
		close(entered)
		<-ctx.Done()
		return nil, false, errors.Join(ctx.Err(), cleanupErr)
	}}
	a := joinedClassificationApp(t, s)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	<-entered
	cancel()
	if err := <-done; !errors.Is(err, cleanupErr) || !errors.Is(err, context.Canceled) {
		t.Fatalf("lifecycle suppressed joined cleanup failure: %v", err)
	}
	if s.closes.Load() != 0 {
		t.Fatal("failed cleanup released original session during Run")
	}
	if err := a.Close(); err != nil || s.closes.Load() != 1 {
		t.Fatalf("Close=%v closes=%d", err, s.closes.Load())
	}
}

// While a second member recovers, or the members start staggered, the
// database answers the classification busy (SQLITE_BUSY_RECOVERY) or
// interrupted (SQLITE_INTERRUPT). The member keeps serving health, stays not
// ready, classifies again and takes the store once the database answers; it
// says in its log that it is waiting and why.
func TestJoinedClassificationWaitsOutTransientDatabaseAnswers(t *testing.T) {
	transient := []error{
		dqlitedriver.Error{Code: dqlitedriver.ErrBusyRecovery, Message: "database is locked"},
		fmt.Errorf("classify: %w", dqlitedriver.Error{Code: 9, Message: "interrupted"}),
	}
	// The store the classification hands over is opened up front, so the
	// bound below measures the retries and not the migrations.
	st, err := store.Open(filepath.Join(t.TempDir(), "classified.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Exec("UPDATE maintenance_phase SET phase = 'frozen', revision = revision + 1 WHERE id = 1").Error; err != nil {
		t.Fatal(err)
	}
	waiting, release, entered := make(chan struct{}), make(chan struct{}), make(chan struct{})
	s := &classifiedJoinedSession{}
	s.classify = func(ctx context.Context, b *bus.Bus) (*store.Store, bool, error) {
		if call := int(s.calls.Load()); call <= len(transient) {
			return nil, false, transient[call-1]
		}
		// Still classifying after the transient answers: the member is up
		// and not ready while the test looks.
		close(waiting)
		<-release
		close(entered)
		return st, false, nil
	}
	a := joinedClassificationApp(t, s)
	var logged syncBuffer
	a.log = slog.New(slog.NewTextHandler(&logged, nil))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	select {
	case <-waiting:
	case err := <-done:
		t.Fatalf("a transient database answer stopped the server: %v", err)
	case <-time.After(2 * time.Minute):
		// Generous: the retries take about a second; a loaded -race run is
		// much slower to start the server.
		t.Fatalf("classification did not retry after transient database answers: %d attempts", s.calls.Load())
	}
	assertJoinedWaitingHTTP(t, a)
	if status := readyzStatus(t, a); status != http.StatusServiceUnavailable {
		t.Fatalf("readyz while classification waits = %d, want 503", status)
	}
	close(release)
	<-entered
	assertJoinedWaitingHTTP(t, a)
	select {
	case err := <-done:
		t.Fatalf("server exited after classification: %v", err)
	default:
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if a.store != st || s.calls.Load() != int32(len(transient)+1) {
		t.Fatalf("store taken %t after %d classifications; want it after %d", a.store == st, s.calls.Load(), len(transient)+1)
	}
	out := logged.String()
	for _, want := range []string{startupWaitLine, startupAnsweredLine, "step=classification", "database is locked"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the log does not say %q:\n%s", want, out)
		}
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
}

// What is not a transient answer stays fatal at once: a corrupt database,
// and an identity conflict even when a busy answer is joined to it.
func TestJoinedClassificationRealDatabaseFailureIsFatal(t *testing.T) {
	busy := dqlitedriver.Error{Code: dqlitedriver.ErrBusy, Message: "database is locked"}
	for _, failure := range []error{
		dqlitedriver.Error{Code: 11, Message: "database disk image is malformed"},
		errors.Join(store.ErrClusterIdentityConflict, busy),
		fmt.Errorf("%w: read migration markers", store.ErrSchemaIncompatible),
	} {
		s := &classifiedJoinedSession{classify: func(context.Context, *bus.Bus) (*store.Store, bool, error) {
			return nil, false, failure
		}}
		a := joinedClassificationApp(t, s)
		if err := a.Run(t.Context()); !errors.Is(err, failure) {
			t.Fatalf("Run under %v = %v", failure, err)
		}
		if a.store != nil || s.calls.Load() != 1 {
			t.Fatalf("%v: classified %d times; want one", failure, s.calls.Load())
		}
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// syncBuffer is a log destination the server's goroutines may write to while
// the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
