package engines

import "testing"

func TestKVTierSupportVocabularyIsClosed(t *testing.T) {
	for _, value := range []KVTierSupport{KVTierUndeclared, KVTierSupported, KVTierUnsupported} {
		if !value.Valid() {
			t.Errorf("%q must be valid", value)
		}
	}
	for _, value := range []KVTierSupport{"yes", "Supported", "unknown"} {
		if value.Valid() {
			t.Errorf("%q must not be valid", value)
		}
	}
}

// The comparison reads the release the way the node page does: the first two
// numbers of what uname -r printed, whatever the distribution appends.
func TestKernelBelow(t *testing.T) {
	for _, tc := range []struct {
		kernel, floor string
		below, known  bool
	}{
		{"4.19.90-89.20.v2401.ky10.x86_64", "5.14", true, true},
		{"4.18.0-425.19.2.13.g1df7bad71f0a.el8.x86_64", "5.14", true, true},
		{"5.14.0-284.el9.x86_64", "5.14", false, true},
		{"5.15.0-113-generic", "5.14", false, true},
		{"6.8.0-147-generic", "5.14", false, true},
		{"5.4.0", "5.14", true, true},
		{"", "5.14", false, false},
		{"unknown", "5.14", false, false},
		{"6.8.0", "", false, false},
		{"6.8.0", "five", false, false},
	} {
		below, known := KernelBelow(tc.kernel, tc.floor)
		if below != tc.below || known != tc.known {
			t.Errorf("KernelBelow(%q, %q) = %v, %v; want %v, %v", tc.kernel, tc.floor, below, known, tc.below, tc.known)
		}
	}
}

func TestValidKernelFloor(t *testing.T) {
	for floor, want := range map[string]bool{"5.14": true, "6.1": true, "": false, "5": false, "5.14.0": false, "v5.14": false, "5.x": false} {
		if got := ValidKernelFloor(floor); got != want {
			t.Errorf("ValidKernelFloor(%q) = %v, want %v", floor, got, want)
		}
	}
}
