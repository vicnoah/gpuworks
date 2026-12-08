package accelerator

import "testing"

func TestCUDADriverShortfall(t *testing.T) {
	for _, tc := range []struct {
		driver, cuda string
		minimum      int
		known, short bool
	}{
		{"550.144.03", "13.0", 580, true, true},
		{"580.126.09", "13.0", 580, true, false},
		{"595.104.02", "13.2", 580, true, false},
		{"550.144.03", "12.4", 525, true, false},
		{"470.82.01", "12.9", 525, true, true},
		// Unknown or unparseable drivers prove nothing.
		{"", "13.0", 580, false, false},
		{"N/A", "13.0", 580, false, false},
		// A CUDA version without a known floor proves nothing either.
		{"550.144.03", "", 0, false, false},
		{"550.144.03", "14.0", 0, false, false},
	} {
		minimum, known, short := CUDADriverShortfall(tc.driver, tc.cuda)
		if minimum != tc.minimum || known != tc.known || short != tc.short {
			t.Errorf("CUDADriverShortfall(%q, %q) = %d, %v, %v; want %d, %v, %v", tc.driver, tc.cuda, minimum, known, short, tc.minimum, tc.known, tc.short)
		}
	}
}

func TestFrameworkDriverFloor(t *testing.T) {
	for _, tc := range []struct {
		framework, version string
		want               int
	}{
		{"cuda", "13.0", 580}, {"CUDA", "12.9", 525}, {"cuda", "11.8", 450},
		{"cuda", "14.0", 0}, {"cuda", "", 0},
		{"cann", "8.1", 0}, {"dtk", "25.04.2", 0}, {"hggc", "13.0", 0}, {"rocm", "6.4", 0}, {"xre", "5.0", 0}, {"metal", "15.0", 0},
	} {
		if got := FrameworkDriverFloor(tc.framework, tc.version); got != tc.want {
			t.Errorf("FrameworkDriverFloor(%q, %q) = %d, want %d", tc.framework, tc.version, got, tc.want)
		}
	}
	if FrameworkWithDriverFloor != "cuda" {
		t.Fatalf("FrameworkWithDriverFloor = %q", FrameworkWithDriverFloor)
	}
}
