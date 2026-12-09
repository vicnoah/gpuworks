package recording

import (
	"context"
	"errors"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
)

// The orphan sweeper compares ListContainers against the desired set and then
// calls Stop/Remove with the reported names, so a listing that disagrees with
// Status would either leak containers or try to delete workloads that do not
// exist. Keep the two views of the same state in step.
func TestListContainersMatchesStatusAndDropsRemovedContainers(t *testing.T) {
	d := New(t.TempDir() + "/spec.json")
	ctx := context.Background()
	if names, err := d.ListContainers(ctx); err != nil || len(names) != 0 {
		t.Fatalf("fresh listing = %v, err=%v", names, err)
	}
	first, err := d.Run(ctx, runtime.WorkloadSpec{Name: "gpuworks-bbb", Image: "image:1"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.Run(ctx, runtime.WorkloadSpec{Name: "gpuworks-aaa", Image: "image:2"})
	if err != nil {
		t.Fatal(err)
	}
	names, err := d.ListContainers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{first, second}
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("listing = %v, want %v", names, want)
	}
	for _, name := range names {
		st, err := d.Status(ctx, name)
		if err != nil || !st.Exists {
			t.Fatalf("listed container %s has status %+v, err=%v", name, st, err)
		}
	}
	if err := d.Remove(ctx, first); err != nil {
		t.Fatal(err)
	}
	if names, err = d.ListContainers(ctx); err != nil || !slices.Equal(names, []string{second}) {
		t.Fatalf("listing after Remove = %v, err=%v", names, err)
	}
}

// The liveness monitor skips the inspect of every container the running
// listing names, so the listing must name exactly the containers Status
// reports running.
func TestRunningContainersNamesExactlyWhatStatusReportsRunning(t *testing.T) {
	d := New(t.TempDir() + "/spec.json")
	ctx := context.Background()
	if names, err := d.RunningContainers(ctx); err != nil || len(names) != 0 {
		t.Fatalf("fresh listing = %v, err=%v", names, err)
	}
	up, err := d.Run(ctx, runtime.WorkloadSpec{Name: "gpuworks-up", Image: "image:1"})
	if err != nil {
		t.Fatal(err)
	}
	stopped, err := d.Run(ctx, runtime.WorkloadSpec{Name: "gpuworks-stopped", Image: "image:1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Stop(ctx, stopped); err != nil {
		t.Fatal(err)
	}
	names, err := d.RunningContainers(ctx)
	if err != nil || !slices.Equal(names, []string{up}) {
		t.Fatalf("running listing = %v, err=%v, want only %s", names, err, up)
	}
	for _, id := range []string{up, stopped} {
		st, err := d.Status(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if listed := slices.Contains(names, id); listed != (st.Exists && st.Running) {
			t.Fatalf("%s: listed=%v but Status=%+v", id, listed, st)
		}
	}
}

// countingWriter records each write's size and fails once failAfter bytes
// have been written (0: never).
type countingWriter struct {
	writes    []int
	total     int
	failAfter int
}

func (w *countingWriter) Write(p []byte) (int, error) {
	if w.failAfter > 0 && w.total+len(p) > w.failAfter {
		return 0, errors.New("sink closed")
	}
	w.writes = append(w.writes, len(p))
	w.total += len(p)
	return len(p), nil
}

// A copy between nodes is paced by a rate-limited writer around SaveImage, so
// an injected size must reach the writer in many small writes, and a
// cancelled copy or a failed sink must stop the stream.
func TestSaveImageStreamsTheInjectedSizeInSmallWrites(t *testing.T) {
	d := New(t.TempDir() + "/spec.json")
	var marker countingWriter
	if err := d.SaveImage(context.Background(), "img", &marker); err != nil || marker.total != len("recording-image") {
		t.Fatalf("default save wrote %d bytes, err=%v", marker.total, err)
	}

	d.InjectSavedImageSize(10<<10 + 7)
	var sized countingWriter
	if err := d.SaveImage(context.Background(), "img", &sized); err != nil {
		t.Fatal(err)
	}
	if sized.total != 10<<10+7 || !slices.Equal(sized.writes, []int{4 << 10, 4 << 10, 2<<10 + 7}) {
		t.Fatalf("sized save wrote %d bytes in %v", sized.total, sized.writes)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var cancelled countingWriter
	if err := d.SaveImage(ctx, "img", &cancelled); !errors.Is(err, context.Canceled) || cancelled.total != 0 {
		t.Fatalf("cancelled save: wrote %d bytes, err=%v", cancelled.total, err)
	}

	failing := countingWriter{failAfter: 5 << 10}
	if err := d.SaveImage(context.Background(), "img", &failing); err == nil || err.Error() != "sink closed" || failing.total != 4<<10 {
		t.Fatalf("failing sink: wrote %d bytes, err=%v", failing.total, err)
	}
}
