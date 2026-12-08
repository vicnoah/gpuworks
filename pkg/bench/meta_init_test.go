package bench

import (
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"testing"
)

// Every binary that imports this package (the server, its command-line
// subcommands, the test binaries that start themselves as fixtures) runs its
// init at process start. Validating the locales must not profile the embedded
// datasets there: that took about 0.4 s and 15 MB on every start, and several
// seconds under -race. The dataset profiles are computed when Dictionary is
// first called.
//
//	go test -run TestPackageInitDoesNotProfileDatasets ./pkg/bench/
func TestPackageInitDoesNotProfileDatasets(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^$")
	cmd.Env = append(os.Environ(), "GODEBUG=inittrace=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("start the test binary without tests: %v\n%s", err, out)
	}
	m := regexp.MustCompile(`(?m)^init gpuworks\.ai/gpuworks/pkg/bench @[^,]+, [^,]+ clock, (\d+) bytes, (\d+) allocs$`).FindSubmatch(out)
	if m == nil {
		t.Fatalf("no init trace line for this package in:\n%s", out)
	}
	bytes, _ := strconv.Atoi(string(m[1]))
	// The locale files are a few KiB; the dataset profile allocates 15 MB.
	if bytes > 1<<20 {
		t.Fatalf("package init allocated %d bytes in %s allocs; it must not profile the embedded datasets", bytes, m[2])
	}
}
