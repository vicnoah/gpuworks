package api

import (
	"encoding/json"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
)

// TestPhysicalGPUClocksWireJSON: the card's SM clock and the throttle
// reasons the server decodes reach the wire as codes with levels.
func TestPhysicalGPUClocksWireJSON(t *testing.T) {
	const at = int64(1_765_000_000_000)
	point := func(value float64) map[string]MetricLatest {
		return map[string]MetricLatest{metricKey("node-a", "0", ""): {Value: value, TimeMS: at}}
	}
	cases := map[string]struct {
		metrics map[string]map[string]MetricLatest
		want    string
	}{
		"thermal slowdown at the power cap": {
			map[string]map[string]MetricLatest{
				"gpuworks_gpu_sm_clock_mhz":     point(1530),
				"gpuworks_gpu_sm_clock_max_mhz": point(2430),
				"gpuworks_gpu_throttle_reasons": point(0x24),
			},
			`{"sm_mhz":1530,"sm_max_mhz":2430,"limits":[{"code":"SW_THERMAL","level":"warning"},{"code":"POWER_CAP","level":"info"}],"level":"warning"}`,
		},
		"idle card": {
			map[string]map[string]MetricLatest{
				"gpuworks_gpu_sm_clock_mhz":     point(180),
				"gpuworks_gpu_sm_clock_max_mhz": point(2430),
				"gpuworks_gpu_throttle_reasons": point(0x1),
			},
			`{"sm_mhz":180,"sm_max_mhz":2430,"limits":[],"level":"ok"}`,
		},
		"reasons not reported": {
			map[string]map[string]MetricLatest{
				"gpuworks_gpu_sm_clock_mhz":     point(2415),
				"gpuworks_gpu_sm_clock_max_mhz": point(2430),
			},
			`{"sm_mhz":2415,"sm_max_mhz":2430,"limits":null,"level":""}`,
		},
	}
	for name, c := range cases {
		var item dto.PhysicalGPU
		applyPhysicalMetrics(&item, c.metrics, "node-a", 0)
		raw, err := json.Marshal(item.Load.Clocks)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != c.want {
			t.Errorf("%s: clocks\n got %s\nwant %s", name, raw, c.want)
		}
	}
	// A card that reports no clock at all has no clocks object.
	var item dto.PhysicalGPU
	applyPhysicalMetrics(&item, map[string]map[string]MetricLatest{"gpuworks_gpu_utilization": point(3)}, "node-a", 0)
	raw, _ := json.Marshal(item.Load)
	if want := `{"utilization_pct":3,"updated_at":"2025-12-06T05:46:40Z"}`; string(raw) != want {
		t.Fatalf("load without clocks\n got %s\nwant %s", raw, want)
	}
}
