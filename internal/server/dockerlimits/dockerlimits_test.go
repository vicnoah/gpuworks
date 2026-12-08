package dockerlimits

import (
	"slices"
	"testing"
)

// Sizes are converted the way docker run converts them (go-units
// RAMInBytes, which the daemon uses for --memory); the cases are its own.
func TestRAMBytesMatchesDocker(t *testing.T) {
	for value, want := range map[string]int64{
		"32": 32, "32b": 32, "32B": 32, "32k": 32 << 10, "32K": 32 << 10, "32kb": 32 << 10, "32Kb": 32 << 10,
		"32Mb": 32 << 20, "32Gb": 32 << 30, "32Tb": 32 << 40, "32Pb": 32 << 50, "32PB": 32 << 50, "32P": 32 << 50,
		"32.3": 32, "1.5g": 1610612736, "32 mb": 32 << 20, "32GiB": 32 << 30,
	} {
		if got, ok := RAMBytes(value); !ok || got != want {
			t.Errorf("%q = %d %v, want %d", value, got, ok, want)
		}
	}
	for _, value := range []string{"", "hello", "-32", " 32 ", "32m b", "32bm"} {
		if got, ok := RAMBytes(value); ok {
			t.Errorf("%q = %d, want refused", value, got)
		}
	}
}

// Every spelling docker takes, each read as docker reads it.
func TestSplitReadsTheLimitsAsDockerDoes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		kept    []string
		limits  Limits
		dropped []string
	}{
		{"none", []string{"--ipc=host", "--cpuset-cpus", "0-7"}, []string{"--ipc=host", "--cpuset-cpus", "0-7"}, Limits{}, nil},
		{"separate values", []string{"--cpus", "2.5", "--memory", "64g"}, []string{}, Limits{2500, 64 << 30}, nil},
		{"inline values", []string{"--cpus=0.5", "--ulimit", "memlock=-1", "--memory=512m"}, []string{"--ulimit", "memlock=-1"}, Limits{500, 512 << 20}, nil},
		{"form rows", []string{"--cpus 4", "--memory 8g"}, []string{}, Limits{4000, 8 << 30}, nil},
		{"short memory", []string{"-m", "1g", "-m2g"}, []string{}, Limits{0, 2 << 30}, nil},
		{"combined short", []string{"-itm", "16g"}, []string{"-it"}, Limits{0, 16 << 30}, nil},
		{"value letter before m", []string{"-um"}, []string{"-um"}, Limits{}, nil},
		{"quota over period", []string{"--cpu-quota=150000", "--cpu-period", "50000"}, []string{}, Limits{3000, 0}, nil},
		{"quota alone", []string{"--cpu-quota", "250000"}, []string{}, Limits{2500, 0}, nil},
		{"period alone", []string{"--cpu-period=50000"}, []string{}, Limits{}, []string{"--cpu-period"}},
		{"cpus wins", []string{"--cpus", "4", "--cpu-quota=200000"}, []string{}, Limits{4000, 0}, []string{"--cpu-quota"}},
		{"no field", []string{"--memory-swap=-1", "--memory-reservation", "8g"}, []string{}, Limits{}, []string{"--memory-swap", "--memory-reservation"}},
		{"unparsable", []string{"--memory=lots", "--cpus", "-1", "--privileged"}, []string{"--privileged"}, Limits{}, []string{"--cpus", "--memory"}},
	} {
		kept, limits, dropped := Split(tc.args)
		var options []string
		for _, d := range dropped {
			options = append(options, d.Option)
		}
		if !slices.Equal(kept, tc.kept) || limits != tc.limits || !slices.Equal(options, tc.dropped) {
			t.Errorf("%s: kept %q limits %+v dropped %v, want %q %+v %v", tc.name, kept, limits, options, tc.kept, tc.limits, tc.dropped)
		}
	}
}

// The log line for a dropped limit says why. docker's own spellings of no
// limit (0, and a quota of -1) are said to be that, not a value that failed
// to parse, so whoever reads the migration log does not look for bad data.
func TestSplitSaysWhenADroppedLimitStatedNoLimit(t *testing.T) {
	reasons := func(args ...string) map[string]string {
		_, _, dropped := Split(args)
		out := map[string]string{}
		for _, d := range dropped {
			out[d.Option] = d.Reason
		}
		return out
	}
	const noLimit = "states no limit, the same as leaving the field unset"
	for _, args := range [][]string{{"--cpus=0"}, {"--cpu-quota", "-1"}, {"--memory", "0"}} {
		for option, reason := range reasons(args...) {
			if reason != noLimit {
				t.Errorf("%v: %s reason %q, want %q", args, option, reason, noLimit)
			}
		}
		if len(reasons(args...)) != 1 {
			t.Errorf("%v: dropped %v, want one", args, reasons(args...))
		}
	}
	got := reasons("--cpus", "-1", "--memory=lots", "--cpu-quota=x")
	if got["--cpus"] != "not a CPU count" || got["--memory"] != "not a memory size" {
		t.Errorf("unparsable values: %v", got)
	}
}
