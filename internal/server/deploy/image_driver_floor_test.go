package deploy

import "testing"

func TestDriverFloorOf(t *testing.T) {
	floor, ok := DriverFloorOf(cuda13Candidate("official"))
	if !ok || floor.Image != cuda13Runner || floor.Minimum != 580 || !floor.Hard || floor.FrameworkVersion != "13.0" {
		t.Fatalf("official: %+v %v", floor, ok)
	}
	if floor, ok := DriverFloorOf(cuda13Candidate("custom")); !ok || floor.Hard {
		t.Fatalf("custom: %+v %v, want an advisory floor", floor, ok)
	}
	for _, c := range []ImageCandidate{
		{Framework: "cann", FrameworkVersion: "8.1", ImageRef: "x", Source: "official"},
		{Framework: "cuda", FrameworkVersion: "", ImageRef: "x", Source: "official"},
		{Framework: "", FrameworkVersion: "13.0", ImageRef: "x", Source: "official"},
	} {
		if floor, ok := DriverFloorOf(c); ok {
			t.Errorf("%+v has a floor %+v", c, floor)
		}
	}
}

func TestDriverFloorShort(t *testing.T) {
	floor, _ := DriverFloorOf(cuda13Candidate("official"))
	for _, tc := range []struct {
		vendor, framework, driver string
		short                     bool
	}{
		{"nvidia", "cuda", "550.144.03", true},
		{"nvidia", "", "550.144.03", true},
		{"", "cuda", "550.144.03", true},
		{"nvidia", "cuda", "580.126.09", false},
		{"nvidia", "cuda", "", false},
		{"ascend", "cann", "25.0.rc1", false},
		{"hygon", "dtk", "6.3.16", false},
		{"ppu", "hggc", "1.6.1", false},
		{"kunlunxin", "xre", "5.0.21.47", false},
		{"amd", "rocm", "6.3.4", false},
		{"", "", "550.144.03", false},
		// A vendor and a framework that disagree are not proven NVIDIA.
		{"nvidia", "cann", "550.144.03", false},
	} {
		if got := floor.Short(tc.vendor, tc.framework, tc.driver); got != tc.short {
			t.Errorf("Short(%q, %q, %q) = %v, want %v", tc.vendor, tc.framework, tc.driver, got, tc.short)
		}
	}
}
