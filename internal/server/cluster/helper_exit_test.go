package cluster

import (
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// exitWith runs a shell that ends the way a database process can: an exit
// status or a signal.
func exitWith(t *testing.T, script string) error {
	t.Helper()
	err := exec.Command("/bin/sh", "-c", script).Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("%q ended with %v, want an exit error", script, err)
	}
	return err
}

func TestALocalWriteStopIsExplainedWithTheDirectoryAndItsRoom(t *testing.T) {
	exited := exitWith(t, "exit 75")
	var asked string
	err := explainHelperExit(exited, "/data/raft", func(path string) (int64, int64, error) {
		asked = path
		return 192 << 20, 4096, nil
	})
	if asked != "/data/raft" {
		t.Fatalf("usage read %q", asked)
	}
	var product *messages.ProductError
	if !errors.As(err, &product) || product.Code() != messages.ErrorClusterDatabaseLocalWriteFailed {
		t.Fatalf("err = %v, want %s", err, messages.ErrorClusterDatabaseLocalWriteFailed)
	}
	want := map[string]any{"path": "/data/raft", "total_bytes": int64(192 << 20), "available_bytes": int64(4096)}
	if !reflect.DeepEqual(product.Params(), want) {
		t.Fatalf("params = %v, want %v", product.Params(), want)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 75 {
		t.Fatalf("the exit is not kept under the code: %v", err)
	}
	for _, part := range []string{"/data/raft", "exit status 75", "4096 of 201326592 bytes are free", "catches up"} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("fallback %q lacks %q", err.Error(), part)
		}
	}
	record := helperExitRecord(err)
	wantRecord := []any{"code", messages.ErrorClusterDatabaseLocalWriteFailed, "path", "/data/raft", "available_bytes", int64(4096), "total_bytes", int64(192 << 20)}
	if !reflect.DeepEqual(record, wantRecord) {
		t.Fatalf("record = %v, want %v", record, wantRecord)
	}
}

// statfs can fail (the directory is gone); the code still stands, without
// the room it could not read.
func TestALocalWriteStopWithoutUsageKeepsOnlyThePath(t *testing.T) {
	err := explainHelperExit(exitWith(t, "exit 75"), "/data/raft", func(string) (int64, int64, error) {
		return 0, 0, syscall.ENOENT
	})
	var product *messages.ProductError
	if !errors.As(err, &product) || !reflect.DeepEqual(product.Params(), map[string]any{"path": "/data/raft"}) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "bytes are free") {
		t.Fatalf("fallback claims a room it did not read: %q", err.Error())
	}
}

// Every other end of the process is left as it is: no code, no record.
func TestOtherHelperExitsAreNotExplained(t *testing.T) {
	usage := func(string) (int64, int64, error) {
		t.Fatal("usage read for an exit that is not a local write stop")
		return 0, 0, nil
	}
	for _, script := range []string{"exit 1", "exit 7", "kill -ABRT $$"} {
		exited := exitWith(t, script)
		if got := explainHelperExit(exited, "/data/raft", usage); got != exited {
			t.Fatalf("%q: %v was replaced by %v", script, exited, got)
		}
		if record := helperExitRecord(exited); record != nil {
			t.Fatalf("%q: record %v", script, record)
		}
	}
	if explainHelperExit(nil, "/data/raft", usage) != nil {
		t.Fatal("no error became one")
	}
	plain := errors.New("start dqlite helper: no such file")
	if explainHelperExit(plain, "/data/raft", usage) != plain {
		t.Fatal("a start failure was replaced")
	}
}

func TestArgumentAfter(t *testing.T) {
	args := []string{"/opt/gpuworks-dqlite", "--dir", "/data/raft", "--address", "127.0.0.1:9001"}
	if got := argumentAfter(args, "--dir"); got != "/data/raft" {
		t.Fatalf("--dir = %q", got)
	}
	if got := argumentAfter(args, "--seeds"); got != "" {
		t.Fatalf("--seeds = %q", got)
	}
	if got := argumentAfter([]string{"x", "--dir"}, "--dir"); got != "" {
		t.Fatalf("a flag without a value gave %q", got)
	}
}
