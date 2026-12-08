package scheduler

import "testing"

// An image whose disk tier needs a newer kernel than the node runs is refused
// there, naming both releases; a node that reports no kernel, or one that
// does not parse, is not refused for it (ADR 0098).
func TestScheduleChecksTheKVDiskTierKernelFloor(t *testing.T) {
	node := NodeSnapshot{UUID: "ppu", DtypeSupported: true, Kernel: "4.19.90-89.20.v2401.ky10.x86_64", GPUs: []GPU{gpu(0, 80, true, 0)}}
	req := Request{WeightBytes: 1 << 30, GPUMemUtil: 0.9, KVDiskMinKernel: "5.14"}
	result := Schedule(req, node)
	if result.OK || result.Message.Code != ReasonKVDiskKernelTooOld {
		t.Fatalf("result = %+v", result)
	}
	if result.Message.Params["kernel"] != node.Kernel || result.Message.Params["min_kernel"] != "5.14" {
		t.Fatalf("params = %v", result.Message.Params)
	}
	for _, kernel := range []string{"5.14.0-284.el9.x86_64", "6.8.0-147-generic", "", "unknown"} {
		node.Kernel = kernel
		if result := Schedule(req, node); !result.OK {
			t.Fatalf("kernel %q refused: %+v", kernel, result)
		}
	}
	node.Kernel = "4.19.90"
	req.KVDiskMinKernel = ""
	if result := Schedule(req, node); !result.OK {
		t.Fatalf("a launch whose image states no floor refused: %+v", result)
	}
}
