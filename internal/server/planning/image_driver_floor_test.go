package planning

import (
	"errors"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
)

const floorRunner = "gpuworks/gpuworks-runner:cuda13.0-vllm0.30.0-r4"

type floorReads struct {
	images map[string]store.Image
	series map[uint]store.ImageSeries
	reads  int
	err    error
	// seriesErr fails GetImageSeries, as a store whose series read fails.
	seriesErr error
}

func (f *floorReads) ImageByRef(ref string) (*store.Image, error) {
	f.reads++
	if f.err != nil {
		return nil, f.err
	}
	image, ok := f.images[ref]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &image, nil
}

func (f *floorReads) GetImageSeries(id uint) (*store.ImageSeries, error) {
	f.reads++
	if f.seriesErr != nil {
		return nil, f.seriesErr
	}
	series, ok := f.series[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &series, nil
}

func officialRunnerReads(source string) *floorReads {
	return &floorReads{images: map[string]store.Image{floorRunner: {ID: 1, SeriesID: 7, Framework: "cuda", FrameworkVersion: "13.0", ImageRef: floorRunner, Source: source, Enabled: true}}}
}

func TestLoadImageDriverFloor(t *testing.T) {
	reads := officialRunnerReads("official")
	floor, err := LoadImageDriverFloor(reads, floorRunner)
	if err != nil || floor == nil || !floor.Hard || floor.Minimum != 580 || floor.Image != floorRunner {
		t.Fatalf("official runner: %+v, %v", floor, err)
	}
	if reads.reads > 2 {
		t.Fatalf("one image costs %d reads, want the row and its series at most", reads.reads)
	}
	if floor, err := LoadImageDriverFloor(officialRunnerReads("custom"), floorRunner); err != nil || floor == nil || floor.Hard {
		t.Fatalf("custom runner: %+v, %v, want an advisory floor", floor, err)
	}
	// An image outside the catalog, or none at all, states no floor.
	for _, ref := range []string{"gpuworks/tensorfold-dsv41-flash17:f212eeab-r1", ""} {
		if floor, err := LoadImageDriverFloor(officialRunnerReads("official"), ref); err != nil || floor != nil {
			t.Errorf("%q: %+v, %v, want no floor", ref, floor, err)
		}
	}
	// A row that leaves its framework to its series reads the series.
	bare := &floorReads{
		images: map[string]store.Image{floorRunner: {ID: 1, SeriesID: 7, FrameworkVersion: "13.0", ImageRef: floorRunner, Source: "official"}},
		series: map[uint]store.ImageSeries{7: {ID: 7, Framework: "cuda"}},
	}
	if floor, err := LoadImageDriverFloor(bare, floorRunner); err != nil || floor == nil || !floor.Hard {
		t.Fatalf("series framework: %+v, %v", floor, err)
	}
	// The series' framework wins over the row's, as imagecatalog.Candidates
	// reads it: a row saying cuda in a cann series states no CUDA floor.
	disagree := &floorReads{
		images: map[string]store.Image{floorRunner: {ID: 1, SeriesID: 7, Framework: "cuda", FrameworkVersion: "13.0", ImageRef: floorRunner, Source: "official"}},
		series: map[uint]store.ImageSeries{7: {ID: 7, Framework: "cann"}},
	}
	if floor, err := LoadImageDriverFloor(disagree, floorRunner); err != nil || floor != nil {
		t.Fatalf("series says cann: %+v, %v, want no floor", floor, err)
	}
	boom := errors.New("database is locked")
	if _, err := LoadImageDriverFloor(&floorReads{err: boom}, floorRunner); !errors.Is(err, boom) {
		t.Fatalf("read failure = %v, want it returned", err)
	}
}

func floorNode(uuid, vendor, framework, driver string) *store.Node {
	return &store.Node{UUID: uuid, Name: "name-" + uuid, GPUVendor: vendor, Framework: framework, GPUDriver: driver}
}

func TestDriverFloorRefusal(t *testing.T) {
	floor := &deploy.DriverFloor{Image: floorRunner, Framework: "cuda", FrameworkVersion: "13.0", Minimum: 580, Hard: true}
	refusal := DriverFloorRefusal(floor, floorNode("old", "nvidia", "cuda", "550.144.03"))
	if refusal == nil || refusal.Code != scheduler.ReasonImageDriverTooOld {
		t.Fatalf("550 node: %+v", refusal)
	}
	want := map[string]any{"image": floorRunner, "framework": "cuda", "framework_version": "13.0", "minimum_driver": 580, "driver": "550.144.03", "node": "name-old"}
	for key, value := range want {
		if refusal.Params[key] != value {
			t.Errorf("param %s = %#v, want %#v", key, refusal.Params[key], value)
		}
	}
	if uuids, _ := refusal.Params[store.EventParamNodeUUIDs].([]string); len(uuids) != 1 || uuids[0] != "old" {
		t.Errorf("node_uuids = %#v, want [old]", refusal.Params[store.EventParamNodeUUIDs])
	}
	for _, node := range []*store.Node{
		floorNode("new", "nvidia", "cuda", "580.126.09"),
		floorNode("unknown", "nvidia", "cuda", ""),
		floorNode("garbled", "nvidia", "cuda", "N/A"),
		floorNode("ascend", "ascend", "cann", "25.0.rc1"),
		floorNode("hygon", "hygon", "dtk", "6.3.16"),
		floorNode("ppu", "ppu", "hggc", "1.6.1"),
		floorNode("kunlun", "kunlunxin", "xre", "5.0.21.47"),
		floorNode("amd", "amd", "rocm", "6.3.4"),
		floorNode("unreported", "", "", "550.144.03"),
	} {
		if refusal := DriverFloorRefusal(floor, node); refusal != nil {
			t.Errorf("%s: refused %+v", node.UUID, refusal)
		}
	}
	if DriverFloorRefusal(nil, floorNode("old", "nvidia", "cuda", "550.144.03")) != nil {
		t.Error("no floor refused a node")
	}
}
