package kube

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/agent/runtime/kube/kubeapi"
)

// StampedLogs asks the API for the kubelet's times (timestamps=true) and the
// lines from since on (sinceTime, whole seconds: since is rounded down, so
// the answer may start earlier than since but never later).
func TestStampedLogsReadsTheKubeletsTimesFromSince(t *testing.T) {
	r := newRig(t, 0)
	ctx := context.Background()
	id, err := r.d.Run(ctx, spec("gpuworks-bbbbbbbbbbbb", 0))
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	r.srv.Logs[id] = "one\ntwo\ntwo\nthree\n"
	r.srv.LogTimes = map[string][]time.Time{id: {base, base.Add(1500 * time.Millisecond), base.Add(1500 * time.Millisecond), base.Add(3 * time.Second)}}
	var d runtime.StampedLogReader = r.d
	read := func(since time.Time) string {
		t.Helper()
		rc, err := d.StampedLogs(ctx, id, false, 0, since)
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		b, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got, want := read(time.Time{}), "2026-12-09T10:00:00.000000000Z one\n2026-12-09T10:00:01.500000000Z two\n2026-12-09T10:00:01.500000000Z two\n2026-12-09T10:00:03.000000000Z three\n"; got != want {
		t.Fatalf("all:\n%q\nwant\n%q", got, want)
	}
	if got, want := read(base.Add(1500*time.Millisecond)), "2026-12-09T10:00:01.500000000Z two\n2026-12-09T10:00:01.500000000Z two\n2026-12-09T10:00:03.000000000Z three\n"; got != want {
		t.Fatalf("since 1.5 s (asked as 1 s):\n%q\nwant\n%q", got, want)
	}
}

// A pod the API server does not know answers 404 to its log; the driver
// returns that as runtime.ErrContainerNotFound, keeping the API's answer.
func TestLogsOfAPodThatIsGoneAreContainerNotFound(t *testing.T) {
	r := newRig(t, 0)
	ctx := context.Background()
	id, err := r.d.Run(ctx, spec("gpuworks-cccccccccccc", 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.d.Remove(ctx, id); err != nil {
		t.Fatal(err)
	}
	if st, err := r.d.Status(ctx, id); err != nil || st.Exists {
		t.Fatalf("status after remove = %+v, %v; want gone", st, err)
	}
	open := map[string]func() (io.ReadCloser, error){
		"Logs":        func() (io.ReadCloser, error) { return r.d.Logs(ctx, id, false, 0) },
		"StampedLogs": func() (io.ReadCloser, error) { return r.d.StampedLogs(ctx, id, false, 0, time.Time{}) },
	}
	for name, open := range open {
		rc, err := open()
		var api *kubeapi.APIError
		if rc != nil || !errors.Is(err, runtime.ErrContainerNotFound) || !errors.As(err, &api) || api.Code != 404 {
			t.Fatalf("%s of a removed pod = %v, %v; want ErrContainerNotFound wrapping the 404", name, rc, err)
		}
	}
}
