package strata_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const gib = int64(1) << 30

type ramNode struct {
	memAvailable int64  // bytes in /proc/meminfo's MemAvailable
	cgroupV2Max  string // memory.max, "" for no v2 file
	cgroupV2Anon int64
	cgroupV1     string // memory/memory.limit_in_bytes, "" for no v1 file
	cgroupV1Rss  int64
}

// runRAMTier writes a run config like the one setup writes for Hy4-Flash SQ-64
// (or the given one), runs gpuworks-ram-tier.py on it against a fake node and
// returns the config's arguments afterwards and the script's output.
func runRAMTier(t *testing.T, cfg map[string]any, mode string, node ramNode, packBytes int64) ([]string, string, error) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		if os.Getenv("GPUWORKS_TEST_STRICT") == "1" {
			t.Fatal("python3 is needed to run gpuworks-ram-tier.py")
		}
		t.Skip("python3 is needed to run gpuworks-ram-tier.py")
	}
	dir := t.TempDir()
	pack := filepath.Join(dir, "Hy4-Flash-SQ-64.strata")
	f, err := os.Create(pack)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(packBytes); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if cfg == nil {
		cfg = map[string]any{
			"exe":  "component:strata-hy4",
			"arch": "hy4flash",
			"args": []any{"--native", pack, "--engram", "/data/e.strata", "--max-context", "131072",
				"--vram-experts-gb", "40.31", "--ram-experts-gb", "15.73"},
		}
		cfg["args_written"] = cfg["args"]
	}
	cfgPath := filepath.Join(dir, "strata-hy4-flash-sq-64.json")
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	meminfo := filepath.Join(dir, "meminfo")
	if err := os.WriteFile(meminfo, []byte("MemTotal:       394000000 kB\nMemAvailable:   "+itoa(node.memAvailable/1024)+" kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cg := filepath.Join(dir, "cgroup")
	if err := os.MkdirAll(filepath.Join(cg, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if node.cgroupV2Max != "" {
		os.WriteFile(filepath.Join(cg, "memory.max"), []byte(node.cgroupV2Max+"\n"), 0o644)
		os.WriteFile(filepath.Join(cg, "memory.stat"), []byte("anon "+itoa(node.cgroupV2Anon)+"\nfile 123\n"), 0o644)
	}
	if node.cgroupV1 != "" {
		os.WriteFile(filepath.Join(cg, "memory", "memory.limit_in_bytes"), []byte(node.cgroupV1+"\n"), 0o644)
		os.WriteFile(filepath.Join(cg, "memory", "memory.stat"), []byte("cache 999\nrss 5\ntotal_cache 999\ntotal_rss "+itoa(node.cgroupV1Rss)+"\n"), 0o644)
	}
	cmd := exec.Command(python, "-I", "gpuworks-ram-tier.py", cfgPath, mode)
	cmd.Env = append(os.Environ(), "GPUWORKS_MEMINFO="+meminfo, "GPUWORKS_CGROUP_ROOT="+cg)
	out, runErr := cmd.CombinedOutput()
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Args        []string `json:"args"`
		ArgsWritten []string `json:"args_written"`
	}
	if err := json.Unmarshal(after, &got); err != nil {
		t.Fatal(err)
	}
	if got.ArgsWritten != nil && strings.Join(got.ArgsWritten, " ") != strings.Join(got.Args, " ") {
		t.Fatalf("args_written %v differs from args %v", got.ArgsWritten, got.Args)
	}
	return got.Args, string(out), runErr
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

func ramFlag(t *testing.T, args []string) string {
	t.Helper()
	for i, a := range args {
		if a == "--ram-experts-gb" && i+1 < len(args) {
			return args[i+1]
		}
	}
	t.Fatalf("no --ram-experts-gb in %v", args)
	return ""
}

// The measured case: an RTX 4090 48 GB with 376 GB of RAM in a cgroup v1
// container (limit 388526768128, 19.7 GB anonymous), where setup planned 15.73.
// The budget rises to the pack's size (62 GB ≈ 57 GiB), since the engine never
// holds more experts than the pack has.
func TestRAMTierRaisesSetupsBudgetToThePackOnABigNode(t *testing.T) {
	args, out, err := runRAMTier(t, nil, "auto", ramNode{
		memAvailable: 348 * gib, cgroupV1: "388526768128", cgroupV1Rss: 19712688128,
	}, 62030467072)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got := ramFlag(t, args); got != "57" {
		t.Fatalf("--ram-experts-gb = %s, want 57 (the pack, 62030467072 bytes); output %s", got, out)
	}
	if !strings.Contains(out, "setup planned 15.73") {
		t.Fatalf("output %q does not say what setup planned", out)
	}
}

// Room is the smaller of MemAvailable and the cgroup limit less its anonymous
// memory, less a reserve of 8 GiB or a tenth.
func TestRAMTierStaysWithinTheContainersRoom(t *testing.T) {
	args, out, err := runRAMTier(t, nil, "auto", ramNode{
		memAvailable: 300 * gib, cgroupV2Max: itoa(48 * gib), cgroupV2Anon: 8 * gib,
	}, 62030467072)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	// 40 GiB of room, 8 GiB reserve -> 32.
	if got := ramFlag(t, args); got != "32" {
		t.Fatalf("--ram-experts-gb = %s, want 32; output %s", got, out)
	}
}

// A node with less room than setup planned keeps setup's value: auto never
// lowers it.
func TestRAMTierNeverLowersSetupsBudget(t *testing.T) {
	args, out, err := runRAMTier(t, nil, "auto", ramNode{memAvailable: 20 * gib, cgroupV2Max: "max"}, 62030467072)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got := ramFlag(t, args); got != "15.73" {
		t.Fatalf("--ram-experts-gb = %s, want setup's 15.73; output %s", got, out)
	}
}

func TestRAMTierExplicitValues(t *testing.T) {
	node := ramNode{memAvailable: 348 * gib}
	args, out, err := runRAMTier(t, nil, "24", node, 62030467072)
	if err != nil || ramFlag(t, args) != "24" {
		t.Fatalf("N: args %v err %v output %s", args, err, out)
	}
	args, out, err = runRAMTier(t, nil, "setup", node, 62030467072)
	if err != nil || ramFlag(t, args) != "15.73" {
		t.Fatalf("setup: args %v err %v output %s", args, err, out)
	}
	_, out, err = runRAMTier(t, nil, "lots", node, 62030467072)
	if err == nil || !strings.Contains(out, "not a number of GiB") {
		t.Fatalf("a bad value must stop the start: err %v output %s", err, out)
	}
}

// Other engines and setup's SSD modes are left as setup wrote them.
func TestRAMTierLeavesOtherConfigsAlone(t *testing.T) {
	node := ramNode{memAvailable: 348 * gib}
	inkling := map[string]any{"exe": "component:strata-inkling", "arch": "inkling",
		"args": []any{"--vram-experts-gb", "20", "--ram-experts-gb", "4"}}
	args, out, err := runRAMTier(t, inkling, "auto", node, 1)
	if err != nil || ramFlag(t, args) != "4" {
		t.Fatalf("inkling: args %v err %v output %s", args, err, out)
	}
	ssd := map[string]any{"exe": "component:strata-hy4", "arch": "hy4flash",
		"args": []any{"--ssd-experts", "--ram-experts-gb", "0"}}
	args, out, err = runRAMTier(t, ssd, "auto", node, 1)
	if err != nil || ramFlag(t, args) != "0" {
		t.Fatalf("ssd mode: args %v err %v output %s", args, err, out)
	}
}
