//go:build linux && dqlite

package app

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// Pending references are reported when they first appear, then at most once
// per materialPendingReportEvery while they last, with a count and one path.
func TestMaterialReferencesPendingIsReportedThrottled(t *testing.T) {
	var out bytes.Buffer
	a := &App{log: slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelInfo}))}
	base := time.Now()
	lines := func() int { return strings.Count(out.String(), "cluster material references are pending replication") }

	a.materialReferencesPendingObserved(base, nil)
	if out.Len() != 0 {
		t.Fatalf("nothing pending was reported: %s", out.String())
	}
	a.materialReferencesPendingObserved(base, []string{"model-logos/b.jpg", "model-logos/a.png"})
	if lines() != 1 || !strings.Contains(out.String(), "level=WARN") || !strings.Contains(out.String(), "pending=2") || !strings.Contains(out.String(), "example=model-logos/a.png") {
		t.Fatalf("first pending pass was not reported with count and example: %s", out.String())
	}
	a.materialReferencesPendingObserved(base.Add(materialPendingReportEvery-time.Second), []string{"model-logos/a.png"})
	if lines() != 1 {
		t.Fatalf("pending was reported again within the period: %s", out.String())
	}
	a.materialReferencesPendingObserved(base.Add(materialPendingReportEvery), []string{"model-logos/a.png"})
	if lines() != 2 || !strings.Contains(out.String(), "pending_for=5m0s") {
		t.Fatalf("lasting pending was not reported after the period: %s", out.String())
	}
	a.materialReferencesPendingObserved(base.Add(materialPendingReportEvery+time.Minute), nil)
	if !strings.Contains(out.String(), "cluster material references are no longer pending") {
		t.Fatalf("the end of a reported pending run was not reported: %s", out.String())
	}
	out.Reset()
	a.materialReferencesPendingObserved(base.Add(materialPendingReportEvery+2*time.Minute), []string{"model-logos/c.png"})
	if lines() != 1 || !strings.Contains(out.String(), "pending_for=0s") {
		t.Fatalf("a new pending run was not reported at once: %s", out.String())
	}
}

// Server-origin runs naming an unmanaged tokenizer file are reported with
// their count and the lowest run id when first seen, then at most once per
// period while they last, and their disappearance is reported once.
func TestUnmanagedTokenizerRunsAreReportedThrottled(t *testing.T) {
	var out bytes.Buffer
	a := &App{log: slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelInfo}))}
	base := time.Now()
	lines := func() int {
		return strings.Count(out.String(), "benchmark runs name a server tokenizer file that is not a managed upload or fetch")
	}

	a.unmanagedTokenizerRunsObserved(base, nil)
	if out.Len() != 0 {
		t.Fatalf("no unmanaged run was reported: %s", out.String())
	}
	a.unmanagedTokenizerRunsObserved(base, []uint{9, 4, 7})
	if lines() != 1 || !strings.Contains(out.String(), "level=WARN") || !strings.Contains(out.String(), "runs=3") || !strings.Contains(out.String(), "example_run_id=4") {
		t.Fatalf("first unmanaged pass was not reported with count and lowest run id: %s", out.String())
	}
	a.unmanagedTokenizerRunsObserved(base.Add(materialPendingReportEvery-time.Second), []uint{4})
	if lines() != 1 {
		t.Fatalf("unmanaged runs were reported again within the period: %s", out.String())
	}
	a.unmanagedTokenizerRunsObserved(base.Add(materialPendingReportEvery), []uint{4})
	if lines() != 2 || !strings.Contains(out.String(), "present_for=5m0s") {
		t.Fatalf("lasting unmanaged runs were not reported after the period: %s", out.String())
	}
	a.unmanagedTokenizerRunsObserved(base.Add(materialPendingReportEvery+time.Minute), nil)
	if !strings.Contains(out.String(), "no benchmark run names an unmanaged server tokenizer file any more") || !strings.Contains(out.String(), "level=INFO") {
		t.Fatalf("the end of the unmanaged runs was not reported: %s", out.String())
	}
	// The pending-reference notice is a separate record: one does not
	// throttle or end the other.
	out.Reset()
	a.materialReferencesPendingObserved(base, []string{"model-logos/a.png"})
	a.unmanagedTokenizerRunsObserved(base.Add(materialPendingReportEvery+2*time.Minute), []uint{11})
	if lines() != 1 || !strings.Contains(out.String(), "cluster material references are pending replication") {
		t.Fatalf("the two notices interfered: %s", out.String())
	}
}
