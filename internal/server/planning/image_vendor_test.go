package planning

import (
	"errors"
	"reflect"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/nodelabel"
	"gpuworks.ai/gpuworks/internal/server/store"
)

const vendorRunner = "gpuworks/gpuworks-runner:dtk26.04-vllm0.18.1-r2"

// TestLoadImageVendor pins the vendor an automatic placement takes from an
// explicit image (ADR 0019, 2026-12-04 amendment): the one the catalog's
// framework implies, the series' framework winning, and none for an image
// the catalog cannot place.
func TestLoadImageVendor(t *testing.T) {
	readFailed := errors.New("image row read failed")
	seriesFailed := errors.New("series read failed")
	row := func(framework string, series uint) map[string]store.Image {
		return map[string]store.Image{vendorRunner: {ID: 1, SeriesID: series, Framework: framework, ImageRef: vendorRunner, Source: "official", Enabled: true}}
	}
	for _, tc := range []struct {
		name    string
		reads   *floorReads
		image   string
		want    string
		wantErr error
	}{
		{name: "not in the catalog", reads: &floorReads{images: row("dtk", 0)}, image: "registry.example/user/vllm:latest"},
		{name: "no image", reads: &floorReads{images: row("dtk", 0)}, image: "  "},
		{name: "framework implies no vendor", reads: &floorReads{images: row("", 0)}, image: vendorRunner},
		{name: "unknown framework", reads: &floorReads{images: row("rocm-ish", 0)}, image: vendorRunner},
		{name: "dtk is hygon", reads: &floorReads{images: row("dtk", 0)}, image: vendorRunner, want: "hygon"},
		{name: "hggc is ppu", reads: &floorReads{images: row("hggc", 0)}, image: vendorRunner, want: "ppu"},
		{name: "reference is trimmed", reads: &floorReads{images: row("cann", 0)}, image: " " + vendorRunner + " ", want: "ascend"},
		{name: "series framework wins over the row's",
			reads: &floorReads{images: row("hggc", 7), series: map[uint]store.ImageSeries{7: {ID: 7, Framework: "dtk"}}},
			image: vendorRunner, want: "hygon"},
		{name: "row framework when the series is gone", reads: &floorReads{images: row("dtk", 7)}, image: vendorRunner, want: "hygon"},
		{name: "row read error propagates", reads: &floorReads{images: row("dtk", 0), err: readFailed}, image: vendorRunner, wantErr: readFailed},
		{name: "series read error propagates",
			reads: &floorReads{images: row("dtk", 7), series: map[uint]store.ImageSeries{7: {ID: 7, Framework: "dtk"}}, seriesErr: seriesFailed},
			image: vendorRunner, wantErr: seriesFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := LoadImageVendor(tc.reads, tc.image)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) || got != "" {
					t.Fatalf("LoadImageVendor = %q, %v, want %v", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("LoadImageVendor = %q, %v, want %q", got, err, tc.want)
			}
			if tc.reads.reads > 2 {
				t.Fatalf("one image costs %d reads, want the row and its series at most", tc.reads.reads)
			}
		})
	}
}

func TestWithVendor(t *testing.T) {
	pinned := nodelabel.Requirements{nodelabel.KeyNode: {"node-1"}}
	for _, tc := range []struct {
		name   string
		reqs   nodelabel.Requirements
		vendor string
		want   nodelabel.Requirements
	}{
		{name: "fills a missing vendor", reqs: pinned, vendor: "hygon",
			want: nodelabel.Requirements{nodelabel.KeyNode: {"node-1"}, nodelabel.KeyVendor: {"hygon"}}},
		{name: "fills nil requirements", vendor: "ppu", want: nodelabel.Requirements{nodelabel.KeyVendor: {"ppu"}}},
		{name: "a value that is not a vendor changes nothing", reqs: pinned, vendor: "not-a-vendor", want: pinned},
		{name: "no vendor changes nothing", reqs: pinned, want: pinned},
		{name: "a stated vendor is not overwritten", reqs: nodelabel.Requirements{nodelabel.KeyVendor: {"ppu"}}, vendor: "hygon",
			want: nodelabel.Requirements{nodelabel.KeyVendor: {"ppu"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := cloneRequirements(tc.reqs)
			got := WithVendor(tc.reqs, tc.vendor)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("WithVendor = %v, want %v", got, tc.want)
			}
			if !reflect.DeepEqual(tc.reqs, before) {
				t.Fatalf("WithVendor changed its input to %v", tc.reqs)
			}
		})
	}
}

func cloneRequirements(reqs nodelabel.Requirements) nodelabel.Requirements {
	if reqs == nil {
		return nil
	}
	out := make(nodelabel.Requirements, len(reqs))
	for key, values := range reqs {
		out[key] = append([]string(nil), values...)
	}
	return out
}
