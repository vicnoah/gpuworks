//go:build linux && dqlite

package app

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// The shape a writer stores for a detail or logo reference: a plain file
// name, or a clean absolute path ending in one. Which directory an absolute
// path names is not the row's alone to say, so it passes here.
func TestMaterialReferenceShapeFaultJudgesOnlyTheRow(t *testing.T) {
	for _, tc := range []struct {
		ref, want string
	}{
		{"run-1-point-1.jsonl.gz", ""},
		{"/data/benchmark-artifacts/run-1-point-1.jsonl.gz", ""},
		{"/another/member/benchmark-artifacts/run-1-point-1.jsonl.gz", ""},
		{"", "the reference is not in clean form"},
		{"/data/benchmark-artifacts/./x.gz", "the reference is not in clean form"},
		{"/data/benchmark-artifacts/x.gz/", "the reference is not in clean form"},
		{"a\\b.gz", "the reference is not in clean form"},
		{"x\x00.gz", "the reference is not in clean form"},
		{"/", "the reference does not end in a plain file name"},
		{"sub/x.gz", "the reference is not a plain file name"},
		{"../x.gz", "the reference is not a plain file name"},
		{"..", "the reference is not a plain file name"},
		{".", "the reference is not a plain file name"},
	} {
		if got := materialReferenceShapeFault(tc.ref); got != tc.want {
			t.Errorf("materialReferenceShapeFault(%q) = %q, want %q", tc.ref, got, tc.want)
		}
	}
}

// Rows left out for what they alone say are reported when they first
// appear, then at most once per period with their count and the first row,
// and their disappearance once; the notice is its own record.
func TestMaterialRowFaultsAreReportedThrottled(t *testing.T) {
	var out bytes.Buffer
	a := &App{log: slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelInfo}))}
	base := time.Now()
	lines := func() int {
		return strings.Count(out.String(), "replicated rows name material in a shape no member can hold")
	}
	faults := []MaterialRowFault{
		{Class: MaterialOfflineImage, Row: "image 4", Reason: "offline_blob_path is not a plain file name"},
		{Class: MaterialModelLogo, Row: "model 9", Reason: "the reference is not a plain file name"},
	}

	a.materialRowFaultsObserved(base, nil)
	if out.Len() != 0 {
		t.Fatalf("no row fault was reported: %s", out.String())
	}
	a.materialRowFaultsObserved(base, faults)
	if lines() != 1 || !strings.Contains(out.String(), "level=WARN") || !strings.Contains(out.String(), "rows=2") ||
		!strings.Contains(out.String(), "example_class=offline-image") || !strings.Contains(out.String(), `example_row="image 4"`) {
		t.Fatalf("first row faults were not reported with count and row: %s", out.String())
	}
	a.materialRowFaultsObserved(base.Add(materialPendingReportEvery-time.Second), faults)
	if lines() != 1 {
		t.Fatalf("row faults were reported again within the period: %s", out.String())
	}
	a.materialRowFaultsObserved(base.Add(materialPendingReportEvery), faults[1:])
	if lines() != 2 || !strings.Contains(out.String(), "rows=1") {
		t.Fatalf("lasting row faults were not reported after the period: %s", out.String())
	}
	a.materialRowFaultsObserved(base.Add(materialPendingReportEvery+time.Minute), nil)
	if !strings.Contains(out.String(), "no replicated row names material in a shape no member can hold any more") {
		t.Fatalf("the end of the row faults was not reported: %s", out.String())
	}
	out.Reset()
	a.unmanagedTokenizerRunsObserved(base, []uint{3})
	a.materialRowFaultsObserved(base.Add(materialPendingReportEvery+2*time.Minute), faults)
	if lines() != 1 {
		t.Fatalf("the row fault notice shares a record with another notice: %s", out.String())
	}
}
