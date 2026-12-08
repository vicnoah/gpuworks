package planning

import (
	"encoding/json"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/estimate"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/server/yieldpolicy"
)

const gibibyte = int64(1) << 30

// limitedInstance is an awake instance launched with memoryLimit (0 none).
func limitedInstance(uuid string, memoryLimit int64, nnodes int) store.Instance {
	desired := proto.InstanceDesiredState{UUID: uuid, DesiredState: "running", Sleepable: true}
	if memoryLimit > 0 {
		desired.Resources = &proto.ContainerResources{MemoryBytes: memoryLimit, MemorySource: proto.ContainerResourceSourceDeployment}
	}
	raw, _ := json.Marshal(desired)
	return store.Instance{UUID: uuid, State: proto.InstRunning, NNodes: nnodes, DesiredStateJSON: string(raw)}
}

// launchedWith records weightBytes as the weight total in's launch was
// resolved with, as the controller does (ScheduleRecord.Breakdown).
func launchedWith(in store.Instance, weightBytes int64) store.Instance {
	in.ScheduleExpl = ScheduleRecord{Breakdown: estimate.Breakdown{WeightBytes: weightBytes}}.Encode()
	return in
}

// An L1 sleep is refused when the weights it moves into the engine's host
// memory, the CPU KV tier it already holds and the engine process's own
// memory exceed the container memory limit; each rank holds its own share of
// the weights and tier and its own process; an instance with no limit, asleep,
// filling no replica, or already holding an L1 buffer is not refused. No
// store is opened.
func TestL1MemoryLimitRefusal(t *testing.T) {
	node := func(in *store.Instance) string { return "node-of-" + in.UUID }
	asleep := limitedInstance("asleep", 8*gibibyte, 1)
	asleep.SleepLevel = 1
	held := limitedInstance("held", 8*gibibyte, 1)
	held.L1HostBufferHeld = true
	failed := limitedInstance("failed", 8*gibibyte, 1)
	failed.State = proto.InstFailed
	for _, tc := range []struct {
		name                   string
		weights, tier, process int64
		named                  []store.Instance
		want                   map[string]any
	}{
		{"weights and tier fit", 16 * gibibyte, 8 * gibibyte, 0, []store.Instance{limitedInstance("a", 32*gibibyte, 1)}, nil},
		{"exactly at the limit", 24 * gibibyte, 8 * gibibyte, 0, []store.Instance{limitedInstance("a", 32*gibibyte, 1)}, nil},
		{"tier tips it over", 24 * gibibyte, 9 * gibibyte, 0, []store.Instance{limitedInstance("a", 32*gibibyte, 1)},
			map[string]any{"node": "node-of-a", "limit_gib": "32.0", "need_gib": "33.0"}},
		{"the process tips it over", 24 * gibibyte, 6 * gibibyte, 3 * gibibyte, []store.Instance{limitedInstance("a", 32*gibibyte, 1)},
			map[string]any{"node": "node-of-a", "limit_gib": "32.0", "need_gib": "33.0"}},
		{"the second instance is the one", 16 * gibibyte, 0, 0, []store.Instance{limitedInstance("roomy", 32*gibibyte, 1), limitedInstance("tight", 8*gibibyte, 1)},
			map[string]any{"node": "node-of-tight", "limit_gib": "8.0", "need_gib": "16.0"}},
		{"two ranks hold half each", 48 * gibibyte, 8 * gibibyte, 0, []store.Instance{limitedInstance("rank", 28*gibibyte, 2)}, nil},
		{"each rank holds its whole process", 48 * gibibyte, 8 * gibibyte, 1 * gibibyte, []store.Instance{limitedInstance("rank", 28*gibibyte, 2)},
			map[string]any{"node": "node-of-rank", "limit_gib": "28.0", "need_gib": "29.0"}},
		{"no limit", 400 * gibibyte, 0, 0, []store.Instance{limitedInstance("free", 0, 1)}, nil},
		{"asleep, held, failed", 400 * gibibyte, 0, 0, []store.Instance{asleep, held, failed}, nil},
		{"unknown weights", 0, 64 * gibibyte, 0, []store.Instance{limitedInstance("a", 8*gibibyte, 1)}, nil},
		{"the launch's weights over the model's", 16 * gibibyte, 0, 0, []store.Instance{launchedWith(limitedInstance("a", 24*gibibyte, 1), 30*gibibyte)},
			map[string]any{"node": "node-of-a", "limit_gib": "24.0", "need_gib": "30.0"}},
		{"the launch's weights under the model's", 30 * gibibyte, 0, 0, []store.Instance{launchedWith(limitedInstance("a", 24*gibibyte, 1), 16*gibibyte)}, nil},
		{"the launch's weights where the model's are unknown", 0, 0, 0, []store.Instance{launchedWith(limitedInstance("a", 24*gibibyte, 1), 30*gibibyte)},
			map[string]any{"node": "node-of-a", "limit_gib": "24.0", "need_gib": "30.0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := L1MemoryLimitRefusal(tc.weights, tc.tier, tc.process, tc.named, node)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("refused: %+v", got)
				}
				return
			}
			if got == nil || got.Code != messages.ErrorSleepMemoryLimitInsufficient {
				t.Fatalf("refusal = %+v, want %s", got, messages.ErrorSleepMemoryLimitInsufficient)
			}
			for key, value := range tc.want {
				if got.Params[key] != value {
					t.Errorf("params[%s] = %v, want %v (all %v)", key, got.Params[key], value, got.Params)
				}
			}
		})
	}
}

// Through ResolveSleepLevel on a stored deployment: an instance launched
// under a limit its model's weights and its CPU KV tier do not fit falls back
// to L2 when the level is auto and is refused when L1 is asked for; the tier
// counts only when the engine's own command runs (a manual command does not
// carry it), and a roomy host does not lift the refusal.
func TestResolveSleepLevelHonoursTheMemoryLimit(t *testing.T) {
	st, _, dep := residueFixture(t, 20*gibibyte, "bfloat16")
	limit := 24 * gibibyte
	desired := proto.InstanceDesiredState{UUID: "residue-1", DesiredState: "running", Sleepable: true}
	desired.Resources = &proto.ContainerResources{MemoryBytes: limit, MemorySource: proto.ContainerResourceSourceDeployment}
	raw, _ := json.Marshal(desired)
	if err := st.DB().Model(&store.Instance{}).Where("uuid = ?", "residue-1").Update("spec", string(raw)).Error; err != nil {
		t.Fatal(err)
	}
	roomy := func(string) (int64, int64, bool) { return 500 * gibibyte, 1024 * gibibyte, true }
	resolve := func(t *testing.T, quick, overrides string, pref string) (int, *SleepRefusal) {
		t.Helper()
		if err := st.DB().Model(&store.Deployment{}).Where("id = ?", dep.ID).Updates(map[string]any{"quick_params": quick, "container_overrides": overrides}).Error; err != nil {
			t.Fatal(err)
		}
		fresh, err := st.GetDeployment(dep.ID)
		if err != nil {
			t.Fatal(err)
		}
		insts, err := st.InstancesForDeployment(dep.ID)
		if err != nil {
			t.Fatal(err)
		}
		return ResolveSleepLevel(st, fresh, insts, pref, roomy)
	}
	// 20 GiB of weights fit a 24 GiB limit on their own.
	if level, refusal := resolve(t, `{}`, ``, yieldpolicy.LevelL1); level != proto.SleepLevelL1 || refusal != nil {
		t.Fatalf("no tier: level %d refusal %+v", level, refusal)
	}
	// An 8 GiB CPU KV tier on top does not.
	tier := `{"kv_offloading_size":8}`
	if level, refusal := resolve(t, tier, ``, yieldpolicy.LevelAuto); level != proto.SleepLevelL2 || refusal != nil {
		t.Fatalf("auto with tier: level %d refusal %+v, want L2", level, refusal)
	}
	level, refusal := resolve(t, tier, ``, yieldpolicy.LevelL1)
	if level != 0 || refusal == nil || refusal.Code != messages.ErrorSleepMemoryLimitInsufficient || refusal.Params["need_gib"] != "28.0" || refusal.Params["limit_gib"] != "24.0" || refusal.Params["node"] == "" {
		t.Fatalf("l1 with tier: level %d refusal %+v", level, refusal)
	}
	// A manual command does not run the engine's tier.
	if level, refusal := resolve(t, tier, `{"command_mode":"manual","cmd_display":"python serve.py"}`, yieldpolicy.LevelL1); level != proto.SleepLevelL1 || refusal != nil {
		t.Fatalf("manual command: level %d refusal %+v", level, refusal)
	}
	if level, refusal := resolve(t, tier, ``, yieldpolicy.LevelL2); level != proto.SleepLevelL2 || refusal != nil {
		t.Fatalf("l2: level %d refusal %+v", level, refusal)
	}
}

// An instance whose launch skipped the startup prewarm because its weights do
// not fit its memory limit (the template adds a component the model's own
// size does not count, so the launch's weight total is above the model's) is
// refused every L1 sleep, and an automatic sleep lands at L2: the launch and
// the refusal decide from the same weights (ADR 0121, amendment of
// 2026-12-06). Judged by the model's weights alone, 20 GiB would fit the
// 24 GiB limit, and the instance that never prewarmed would be sent into an
// L1 sleep its engine is killed in.
func TestAnInstanceThatSkippedThePrewarmIsRefusedL1(t *testing.T) {
	st, _, dep := residueFixture(t, 20*gibibyte, "bfloat16")
	limit, launchWeights := 24*gibibyte, 30*gibibyte
	if deploy.L1SleepHostNeedBytes(launchWeights, 0, deploy.EngineProcessHostBytes(dep.Engine), 1) <= limit {
		t.Fatal("the fixture's launch would not skip the prewarm")
	}
	desired := proto.InstanceDesiredState{UUID: "residue-1", DesiredState: "running", Sleepable: true}
	desired.Resources = &proto.ContainerResources{MemoryBytes: limit, MemorySource: proto.ContainerResourceSourceDeployment}
	desired.SkipSleepPrewarm = true
	raw, _ := json.Marshal(desired)
	record := ScheduleRecord{Breakdown: estimate.Breakdown{WeightBytes: launchWeights}}.Encode()
	if err := st.DB().Model(&store.Instance{}).Where("uuid = ?", "residue-1").Updates(map[string]any{"spec": string(raw), "schedule_expl": record}).Error; err != nil {
		t.Fatal(err)
	}
	insts, err := st.InstancesForDeployment(dep.ID)
	if err != nil {
		t.Fatal(err)
	}
	roomy := func(string) (int64, int64, bool) { return 500 * gibibyte, 1024 * gibibyte, true }
	level, refusal := ResolveSleepLevel(st, dep, insts, yieldpolicy.LevelL1, roomy)
	if level != 0 || refusal == nil || refusal.Code != messages.ErrorSleepMemoryLimitInsufficient || refusal.Params["need_gib"] != "30.0" || refusal.Params["limit_gib"] != "24.0" {
		t.Fatalf("explicit L1: level %d refusal %+v, want %s needing 30.0 GiB", level, refusal, messages.ErrorSleepMemoryLimitInsufficient)
	}
	if level, refusal := ResolveSleepLevel(st, dep, insts, yieldpolicy.LevelAuto, roomy); level != proto.SleepLevelL2 || refusal != nil {
		t.Fatalf("auto: level %d refusal %+v, want L2", level, refusal)
	}
}
