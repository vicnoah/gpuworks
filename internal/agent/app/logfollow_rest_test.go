package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/agent/runtime/kube"
	"gpuworks.ai/gpuworks/internal/agent/runtime/kube/kubeapi/kubefake"
	"gpuworks.ai/gpuworks/internal/proto"
)

// The last reader of a stopped container is opened from the position; how
// its opening fails decides the end. A container removed in between (the
// runtime answers not found, as kube's API does) leaves nothing to read and
// the stop is the end; any other failure ends the follow as unavailable,
// naming the runtime. A container already gone when its status is read is
// not asked for its log again.
func TestTheStoppedContainersLastReaderEndsByWhyItCouldNotOpen(t *testing.T) {
	t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	follow := func(t *testing.T, then func(d *stampedLogDriver)) (*stampedLogDriver, error, []string) {
		t.Helper()
		d := newStampedLogDriver()
		d.name = "nerdctl"
		d.add(t0, "serving")
		d.setEndNext(1)
		c := &collected{}
		fl := &logFollow{driver: d, container: "c", tail: 200, state: &logFollowState{}, wait: time.Hour, deliver: c.deliver}
		fl.ended = func() { then(d) }
		err := fl.run(t.Context())
		return d, err, c.get()
	}
	end := func(err error) string {
		var e *proto.LogtailEnd
		if !errors.As(err, &e) {
			return fmt.Sprintf("not an end: %v", err)
		}
		return e.Code + "/" + e.Runtime
	}

	t.Run("removed after its status was read", func(t *testing.T) {
		gone := podLogGone(t)
		d, err, lines := follow(t, func(d *stampedLogDriver) {
			d.setStopped(true)
			d.setOpenErr(gone)
		})
		if got := end(err); got != proto.ErrorLogFollowContainerStopped+"/" || fmt.Sprint(lines) != "[serving]" {
			t.Fatalf("end %s, delivered %q; want the stop, the first reader's line", got, lines)
		}
		if opens := d.openLog(); len(opens) != 2 || opens[1].follow {
			t.Fatalf("readers %+v, want the last one tried", opens)
		}
	})

	t.Run("runtime cannot open the log", func(t *testing.T) {
		failed := exec.Command("gpuworks-no-such-runtime-cli").Start()
		if failed == nil {
			t.Fatal("starting a missing CLI succeeded")
		}
		_, err, lines := follow(t, func(d *stampedLogDriver) {
			d.setStopped(true)
			d.setOpenErr(failed)
		})
		if got := end(err); got != proto.ErrorLogFollowUnavailable+"/nerdctl" || fmt.Sprint(lines) != "[serving]" {
			t.Fatalf("end %s, delivered %q; want unavailable through nerdctl", got, lines)
		}
	})

	t.Run("gone when its status was read", func(t *testing.T) {
		d, err, lines := follow(t, func(d *stampedLogDriver) {
			d.setRemoved()
			d.setOpenErr(errors.New("a removed container's log must not be opened"))
		})
		if got := end(err); got != proto.ErrorLogFollowContainerStopped+"/" || fmt.Sprint(lines) != "[serving]" {
			t.Fatalf("end %s, delivered %q", got, lines)
		}
		if opens := d.openLog(); len(opens) != 1 {
			t.Fatalf("readers %+v, want none after the status said gone", opens)
		}
	})
}

// podLogGone is what the kube driver returns for the log of a pod the API
// server no longer has.
func podLogGone(t *testing.T) error {
	t.Helper()
	srv := kubefake.New(t, "gpuworks-system", "node-1")
	d := kube.New(kube.Options{API: srv.Client(), Namespace: "gpuworks-system", NodeName: "node-1", Log: slog.New(slog.DiscardHandler)})
	rc, err := d.StampedLogs(context.Background(), "gpuworks-removed", false, 0, time.Time{})
	if rc != nil || !errors.Is(err, runtime.ErrContainerNotFound) {
		t.Fatalf("kube log of a missing pod = %v, %v", rc, err)
	}
	return err
}
