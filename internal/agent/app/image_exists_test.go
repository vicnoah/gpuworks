package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/proto"
)

type presenceDriver struct {
	runtime.Driver
	exists bool
	err    error
	ref    string
}

func (d *presenceDriver) ImageExists(_ context.Context, ref string) (bool, error) {
	d.ref = ref
	return d.exists, d.err
}

func (d *presenceDriver) Name() string { return "presence-test" }

func TestImageExistsRPC(t *testing.T) {
	for _, tc := range []struct {
		name   string
		exists bool
		err    error
	}{
		{"present", true, nil}, {"absent", false, nil}, {"runtime failure", false, errors.New("daemon unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &presenceDriver{exists: tc.exists, err: tc.err}
			n := NewNodeRuntime(slog.Default(), d, t.TempDir())
			result, err := n.imageWork().rpcImageExists(context.Background(), json.RawMessage(`{"image_ref":" uncatalogued:v1 "}`))
			if !errors.Is(err, tc.err) {
				t.Fatalf("err=%v", err)
			}
			if d.ref != "uncatalogued:v1" {
				t.Fatalf("ref=%q", d.ref)
			}
			if err == nil && result.(proto.ImageExistsResult).Exists != tc.exists {
				t.Fatalf("result=%+v", result)
			}
		})
	}
	if _, err := (&NodeRuntime{}).imageWork().rpcImageExists(context.Background(), json.RawMessage(`{"image_ref":"repo/image:tag"}`)); err == nil {
		t.Fatal("a node with no runtime answered image.exists")
	}
	for _, raw := range []string{`{}`, `null`, `{`, `{"image_ref":" "}`} {
		if _, err := (&NodeRuntime{}).imageWork().rpcImageExists(context.Background(), json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestStatusSnapshotDoesNotReportFailedInspectionAsAbsent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		present bool
		err     error
	}{
		{"present", true, nil}, {"absent", false, nil},
		{"daemon unavailable", false, errors.New("daemon unavailable")},
		{"cancelled", false, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &presenceDriver{exists: tc.present, err: tc.err}
			n := NewNodeRuntime(slog.Default(), d, t.TempDir())
			images, paths := n.StatusSnapshot(context.Background(), []string{"owned:test"})
			if len(paths) == 0 {
				t.Fatal("non-image status lost")
			}
			if tc.err != nil {
				if len(images) != 0 {
					t.Fatalf("inspection failure became an absence: %+v", images)
				}
			} else if len(images) != 1 || images[0].ImageRef != "owned:test" || images[0].Present != tc.present {
				t.Fatalf("valid presence fact lost: %+v", images)
			}
		})
	}
}

type measuredPresenceDriver struct {
	presenceDriver
	id    string
	size  *int64
	calls int
}

func (d *measuredPresenceDriver) ImagePresence(_ context.Context, ref string) (bool, string, *int64, error) {
	d.calls++
	return d.exists, d.id, d.size, d.err
}
func TestStatusSnapshotReportsRuntimeSizeWithoutDuplicateProbe(t *testing.T) {
	size := int64(8192)
	d := &measuredPresenceDriver{presenceDriver: presenceDriver{exists: true}, id: "sha256:image", size: &size}
	n := NewNodeRuntime(slog.Default(), d, t.TempDir())
	images, _ := n.StatusSnapshot(context.Background(), []string{"image:v1"})
	if d.calls != 1 || d.ref != "" || len(images) != 1 || images[0].ImageID != d.id || images[0].RuntimeSizeBytes == nil || *images[0].RuntimeSizeBytes != size || images[0].SizeBytes != 0 {
		t.Fatalf("calls=%d legacy=%s images=%+v", d.calls, d.ref, images)
	}
	d.err = errors.New("daemon unavailable")
	images, _ = n.StatusSnapshot(context.Background(), []string{"image:v1"})
	if len(images) != 0 {
		t.Fatalf("failed probe invented fact: %+v", images)
	}
}

type batchPresenceDriver struct {
	presenceDriver
	answers []runtime.ImagePresenceAnswer
	err     error
	batches [][]string
}

func (d *batchPresenceDriver) ImagesPresent(_ context.Context, refs []string) ([]runtime.ImagePresenceAnswer, error) {
	d.batches = append(d.batches, append([]string(nil), refs...))
	return d.answers, d.err
}

// A runtime that answers the whole catalog in one look is asked once per
// snapshot, never image by image; what it could not answer stays unreported
// rather than becoming an absence.
func TestStatusSnapshotAsksABatchRuntimeOncePerCatalog(t *testing.T) {
	refs := []string{"a:v1", "b:v1", "c:v1"}
	d := &batchPresenceDriver{answers: []runtime.ImagePresenceAnswer{
		{Present: true}, {Present: false}, {Err: errors.New("unreadable marker")},
	}}
	n := NewNodeRuntime(slog.Default(), d, t.TempDir())
	n.imageWork().replaceCatalog(refs)
	images, paths := n.StatusSnapshot(context.Background(), nil)
	if len(paths) == 0 {
		t.Fatal("non-image status lost")
	}
	if len(d.batches) != 1 || len(d.batches[0]) != 3 || d.ref != "" {
		t.Fatalf("batches=%v single=%q, want the whole catalog in one batch", d.batches, d.ref)
	}
	if len(images) != 2 || images[0] != (proto.ImagePresence{ImageRef: "a:v1", Present: true}) || images[1] != (proto.ImagePresence{ImageRef: "b:v1"}) {
		t.Fatalf("images = %+v", images)
	}
	for name, mutate := range map[string]func(){
		"failed look": func() { d.answers, d.err = nil, errors.New("listing broke") },
		"short answer": func() {
			d.answers, d.err = []runtime.ImagePresenceAnswer{{Present: false}}, nil
		},
	} {
		mutate()
		if images, _ := n.StatusSnapshot(context.Background(), nil); len(images) != 0 {
			t.Fatalf("%s became facts: %+v", name, images)
		}
	}
	n.imageWork().replaceCatalog(nil)
	calls := len(d.batches)
	if images, _ := n.StatusSnapshot(context.Background(), nil); len(images) != 0 || len(d.batches) != calls {
		t.Fatalf("empty catalog asked the runtime: images=%+v batches=%d", images, len(d.batches)-calls)
	}
}
