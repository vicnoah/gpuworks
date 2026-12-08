//go:build linux && dqlite

package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	dqlitedriver "github.com/canonical/go-dqlite/v3/driver"
	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// answeringDriver is a database/sql driver whose every statement fails with
// the error named by its DSN: the way a database's answer reaches a caller
// through database/sql, *sql.Row and *sql.Rows included.
type answeringDriver struct{}

type answeringConn struct{ err error }

var startupAnswers = map[string]error{
	"busy-recovery": dqlitedriver.Error{Code: dqlitedriver.ErrBusyRecovery, Message: "database is locked"},
	"interrupted":   dqlitedriver.Error{Code: 9, Message: "interrupted"},
}

func (answeringDriver) Open(name string) (driver.Conn, error) {
	err, ok := startupAnswers[name]
	if !ok {
		return nil, errors.New("no such answer")
	}
	return answeringConn{err: err}, nil
}

func (c answeringConn) Prepare(string) (driver.Stmt, error) { return nil, c.err }
func (answeringConn) Close() error                          { return nil }
func (c answeringConn) Begin() (driver.Tx, error)           { return nil, c.err }
func (c answeringConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, c.err
}

var registerAnsweringDriver sync.Once

// answering is a pool whose statements all get the named answer.
func answering(t *testing.T, name string) *sql.DB {
	t.Helper()
	registerAnsweringDriver.Do(func() { sql.Register("gpuworks-startup-answers", answeringDriver{}) })
	db, err := sql.Open("gpuworks-startup-answers", name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// answeredReads makes a store's reads whose SQL mentions a table get the
// database's answers first: the read numbered n for that table (from 1)
// gets answers[table][n-1] when that names an answer, and runs otherwise.
type answeredReads struct {
	gorm.ConnPool
	t       *testing.T
	mu      sync.Mutex
	answers map[string][]string
	reads   map[string]int
}

func answerReads(t *testing.T, st *store.Store, answers map[string][]string) *answeredReads {
	t.Helper()
	db := st.DB()
	r := &answeredReads{ConnPool: db.Statement.ConnPool, t: t, answers: answers, reads: map[string]int{}}
	db.ConnPool, db.Statement.ConnPool = r, r
	return r
}

func (r *answeredReads) answer(query string) *sql.DB {
	r.mu.Lock()
	defer r.mu.Unlock()
	for table, answers := range r.answers {
		if !strings.Contains(query, table) {
			continue
		}
		r.reads[table]++
		if n := r.reads[table]; n <= len(answers) && answers[n-1] != "" {
			return answering(r.t, answers[n-1])
		}
	}
	return nil
}

func (r *answeredReads) count(table string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads[table]
}

func (r *answeredReads) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if db := r.answer(query); db != nil {
		return db.QueryContext(ctx, query, args...)
	}
	return r.ConnPool.QueryContext(ctx, query, args...)
}

func (r *answeredReads) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if db := r.answer(query); db != nil {
		return db.QueryRowContext(ctx, query, args...)
	}
	return r.ConnPool.QueryRowContext(ctx, query, args...)
}

func (r *answeredReads) BeginTx(ctx context.Context, options *sql.TxOptions) (gorm.ConnPool, error) {
	return r.ConnPool.(gorm.ConnPoolBeginner).BeginTx(ctx, options)
}

func (r *answeredReads) GetDBConn() (*sql.DB, error) {
	return r.ConnPool.(interface{ GetDBConn() (*sql.DB, error) }).GetDBConn()
}

// classifiedStore is a store the classification hands over, opened before
// the server starts so a bound measures the server and not the migrations,
// in phase (serving or frozen), with the extension markers table a member's
// store has.
func classifiedStore(t *testing.T, phase string) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "classified.db"), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	if phase != "serving" {
		if err := st.DB().Exec("UPDATE maintenance_phase SET phase = ?, revision = revision + 1 WHERE id = 1", phase).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DB().AutoMigrate(&store.NamespaceMigration{}); err != nil {
		t.Fatal(err)
	}
	return st
}

func readyzStatus(t *testing.T, a *App) int {
	t.Helper()
	resp, err := (&http.Client{Timeout: time.Second}).Get("http://" + a.Addr() + "/api/v1/readyz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

const (
	startupWaitLine     = "cluster database cannot answer this member's startup read yet; business stays closed and the member retries"
	startupAnsweredLine = "cluster database answered this member's startup read after waiting"
)

// The reads a member makes right after classification, in the same startup
// window, get the same busy and interrupted answers: the extension schemas'
// markers and the maintenance phase. The member waits them out as it waits
// out the classification's, not ready, and says so for each step.
func TestStartupReadsAfterClassificationWaitOutTransientAnswers(t *testing.T) {
	st := classifiedStore(t, "frozen")
	reads := answerReads(t, st, map[string][]string{
		"namespace_migrations": {"busy-recovery", "interrupted"},
		"maintenance_phase":    {"interrupted", "busy-recovery"},
	})
	entered := make(chan struct{})
	s := &classifiedJoinedSession{classify: func(context.Context, *bus.Bus) (*store.Store, bool, error) {
		close(entered)
		return st, false, nil
	}}
	a := joinedClassificationApp(t, s)
	var logged syncBuffer
	a.log = slog.New(slog.NewTextHandler(&logged, nil))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	<-entered
	deadline := time.Now().Add(30 * time.Second)
	for reads.count("namespace_migrations") < 3 || reads.count("maintenance_phase") < 3 {
		select {
		case err := <-done:
			t.Fatalf("a transient answer after classification stopped the server: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("reads after classification were not repeated: markers %d, phase %d", reads.count("namespace_migrations"), reads.count("maintenance_phase"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	assertJoinedWaitingHTTP(t, a)
	if status := readyzStatus(t, a); status != http.StatusServiceUnavailable {
		t.Fatalf("readyz of a member still starting = %d, want 503", status)
	}
	select {
	case err := <-done:
		t.Fatalf("server exited after waiting out the reads: %v", err)
	default:
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	out := logged.String()
	for _, want := range []string{startupWaitLine, startupAnsweredLine, "step=extension_schemas", "step=maintenance_phase", "database is locked", "interrupted"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the log does not say %q:\n%s", want, out)
		}
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
}

// Installing the joined catalog reads the maintenance phase again; a
// transient answer there is waited out too, and a real failure is not.
func TestJoinedCatalogInstallWaitsOutTransientAnswers(t *testing.T) {
	st := classifiedStore(t, "serving")
	reads := answerReads(t, st, map[string][]string{"maintenance_phase": {"busy-recovery", "interrupted"}})
	a := joinedClassificationApp(t, &classifiedJoinedSession{})
	if err := os.Chmod(a.cfg.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	a.store = st
	var logged syncBuffer
	a.log = slog.New(slog.NewTextHandler(&logged, nil))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := a.installJoinedCatalog(ctx); err != nil {
		t.Fatalf("installing the joined catalog after transient answers: %v", err)
	}
	if n := reads.count("maintenance_phase"); n != 3 {
		t.Fatalf("read the phase %d times, want 3", n)
	}
	if out := logged.String(); !strings.Contains(out, startupWaitLine) || !strings.Contains(out, "step=joined_catalog") {
		t.Fatalf("the wait was not logged:\n%s", out)
	}
	if err := st.DB().Exec("DROP TABLE maintenance_phase").Error; err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := a.installJoinedCatalog(ctx); err == nil || store.StartupClassificationUnanswered.Unanswered(err) {
		t.Fatalf("installing with the phase table gone = %v; want that failure", err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("a real failure was waited on for %s", took)
	}
}

// Only the catalog install's database reads wait. A package received at
// join whose files are damaged (an empty manifest, as a crash mid-write
// leaves) is a finding about this member's disk: the install fails on the
// first attempt and says so, even though the YAML decoder reports it as EOF.
func TestJoinedCatalogInstallFailsAtOnceOnADamagedPackage(t *testing.T) {
	st := classifiedStore(t, "serving")
	digest := strings.Repeat("ab", 32)
	if err := st.DB().Create(&store.InferenceModel{ModelID: "org/model", Source: "user", PackageDigest: digest}).Error; err != nil {
		t.Fatal(err)
	}
	a := joinedClassificationApp(t, &classifiedJoinedSession{})
	if err := os.Chmod(a.cfg.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cached := filepath.Join(a.cfg.DataDir, "gpuworks.db.join", "catalog-packages", digest)
	if err := os.MkdirAll(cached, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cached, "manifest.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a.store = st
	var logged syncBuffer
	a.log = slog.New(slog.NewTextHandler(&logged, nil))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	started := time.Now()
	err := a.installJoinedCatalog(ctx)
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("installing a damaged join package = %v; want its failure", err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("a damaged package was waited on for %s", took)
	}
	if out := logged.String(); strings.Contains(out, startupWaitLine) {
		t.Fatalf("a damaged package was reported as the database not answering:\n%s", out)
	}
}
