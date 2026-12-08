package enginelog

import "testing"

// A vLLM build that cannot run the KV offload a launch asks for stops at
// startup on a line deep in the connector, and the exit alone reads
// "AssertionError" or "ValueError". The three facts have different fixes, so
// each has its own code. Every hit is a line the EngineCore printed on a
// Hygon K100_AI node with the dtk26.04 vLLM images on 2026-12-02, verbatim
// (GWKS-591/592).
func TestMatchNamesWhyKVOffloadCannotStart(t *testing.T) {
	for _, tc := range []struct {
		code, line string
	}{
		// dtk26.04-vllm0.21.0-r4, kv_offloading_size=2: vllm_hcu hands the
		// connector KV caches that are not one tensor per layer.
		{CodeKVOffloadUnsupported, `(EngineCore pid=274) ERROR 12-02 02:08:27 [core.py:1208]     assert isinstance(layer_kv_cache, torch.Tensor)`},
		// dtk26.04-vllm0.21.0-r4, kv_disk_offload: only CPUOffloadingSpec is registered.
		{CodeKVDiskTierUnsupported, `(EngineCore pid=275) ERROR 12-02 02:05:10 [core.py:1208] ValueError: Unsupported spec type: TieringOffloadingSpec`},
		// dtk26.04-vllm0.18.1-r2, kv_offloading_size=2: the tier runs once the
		// hybrid KV cache manager is off.
		{CodeKVOffloadHMAConflict, "(EngineCore pid=276) ERROR 12-02 02:05:00 [core.py:1100] ValueError: Connector OffloadingConnector does not support HMA but HMA is enabled. Please set `--disable-hybrid-kv-cache-manager`."},
	} {
		got := Match([]string{tc.line})
		if len(got) != 1 || got[0].Code != tc.code {
			t.Errorf("Match(%q) = %+v, want %s alone", tc.line, got, tc.code)
		}
	}
	// Lines a healthy start with KV offload prints, from the same runs.
	for _, line := range []string{
		`(EngineCore pid=274) INFO 12-02 02:08:27 [factory.py:51] Creating offloading spec with name: CPUOffloadingSpec`,
		`(EngineCore pid=274) INFO 12-02 02:08:27 [factory.py:64] Creating v1 connector with name: OffloadingConnector and engine_id: d3b7fa23-f7f6-4e04-826d-dd94f44cdd68`,
		`(EngineCore pid=276) INFO 12-02 01:10:57 [kv_connector_model_runner_mixin.py:272] Allocating a cross layer KV cache of shape (9896, 28, 2, 16, 8, 128)`,
	} {
		if got := Match([]string{line}); len(got) != 0 {
			t.Errorf("healthy line %q matched %+v", line, got)
		}
	}
}
