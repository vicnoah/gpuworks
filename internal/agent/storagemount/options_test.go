package storagemount

import (
	"testing"

	"gpuworks.ai/gpuworks/internal/storagerules"
)

// The rule itself is tested in storagerules; the mount manager must apply that
// one, not a copy.
func TestValidateOptionsIsTheSharedRule(t *testing.T) {
	for _, in := range []string{"", " ro , vers=4.2 ", "rw,rw,hard", "rw,suid", "ro,rw", "vers=", "rw;x"} {
		want, wantErr := storagerules.ValidateMountOptions(in)
		got, err := ValidateOptions(in)
		if got != want || (err == nil) != (wantErr == nil) {
			t.Errorf("ValidateOptions(%q) = %q, %v; the shared rule says %q, %v", in, got, err, want, wantErr)
		}
	}
}
