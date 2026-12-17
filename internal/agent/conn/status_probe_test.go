package conn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/agent/gpu"
	"gpuworks.ai/gpuworks/internal/proto"
)

type inventoryProbe struct {
	gpu.FixedProber
	err error
}

func (p *inventoryProbe) Probe(context.Context) ([]proto.GPUInfo, error) {
	return p.GPUs, p.err
}

type partitionProbeHandlers struct {
	inboundHandlers
	probed [][]proto.GPUInfo
	cached int
}

func (h *partitionProbeHandlers) PartitionProbes(_ context.Context, _ []proto.AssetReport, gpus []proto.GPUInfo) []proto.PartitionProbeResult {
	h.probed = append(h.probed, gpus)
	return []proto.PartitionProbeResult{{Backend: "fresh", Status: proto.PartitionProbePassed}}
}

func (h *partitionProbeHandlers) CachedPartitionProbes() []proto.PartitionProbeResult {
	h.cached++
	return []proto.PartitionProbeResult{{Backend: "kept", Status: proto.PartitionProbePassed}}
}

// While the GPU inventory cannot be read, the node keeps reporting its last
// partition probe results: the missing inventory must not be taken as "no
// GPUs", which would rerun the probes against nothing and wipe them.
func TestReportStatusKeepsPartitionProbesWhileGPUProbeFails(t *testing.T) {
	gpus := []proto.GPUInfo{{Index: 0, Vendor: "nvidia", Name: "A100", Healthy: true}}
	h := &partitionProbeHandlers{}

	ctrl := &nopRWC{}
	c := New(Credentials{NodeUUID: "node-1"}, nil, h, &inventoryProbe{FixedProber: gpu.FixedProber{VendorName: "nvidia"}, err: fmt.Errorf("nvidia-smi: no answer within 10s: %w", gpu.ErrCLIUnresponsive)}, slog.Default())
	c.ctrl = ctrl
	c.reportStatus(context.Background())
	got := string(ctrl.BytesCopy())
	if len(h.probed) != 0 || h.cached != 1 {
		t.Fatalf("stalled probe: PartitionProbes calls=%d cached calls=%d, want 0/1", len(h.probed), h.cached)
	}
	for _, want := range []string{`"gpu_probe_ok":false`, `"backend":"kept"`, "no answer within 10s"} {
		if !strings.Contains(got, want) {
			t.Fatalf("stalled status lacks %s: %s", want, got)
		}
	}

	ctrl = &nopRWC{}
	c = New(Credentials{NodeUUID: "node-1"}, nil, h, &gpu.FixedProber{VendorName: "nvidia", GPUs: gpus}, slog.Default())
	c.ctrl = ctrl
	c.reportStatus(context.Background())
	if len(h.probed) != 1 || len(h.probed[0]) != 1 || h.cached != 1 || !strings.Contains(string(ctrl.BytesCopy()), `"backend":"fresh"`) {
		t.Fatalf("recovered probe: PartitionProbes calls=%v cached calls=%d status=%s", h.probed, h.cached, ctrl.BytesCopy())
	}
}

func TestReportStatusMarksOnlyInventoryTimeouts(t *testing.T) {
	for _, tc := range []struct {
		name, vendor string
		err          error
		timeout      bool
	}{
		{"NVIDIA timeout", "nvidia", fmt.Errorf("inventory: %w", gpu.ErrCLIUnresponsive), true},
		{"Ascend timeout", "ascend", gpu.ErrCLIUnresponsive, true},
		{"ordinary error", "ascend", errors.New("timeout mentioned in CLI output"), false},
		{"cancelled", "nvidia", context.Canceled, false},
		{"successful inventory", "nvidia", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			card := proto.GPUInfo{Vendor: tc.vendor, PCIeBDF: "0000:1c:00.0"}
			p := &inventoryProbe{FixedProber: gpu.FixedProber{VendorName: tc.vendor, GPUs: []proto.GPUInfo{card}}, err: tc.err}
			ctrl := &nopRWC{}
			c := New(Credentials{NodeUUID: "node-1"}, nil, &inboundHandlers{}, p, slog.Default())
			c.ctrl = ctrl
			c.reportStatus(context.Background())
			var env proto.Envelope
			if err := json.Unmarshal(ctrl.BytesCopy(), &env); err != nil {
				t.Fatal(err)
			}
			var wire struct {
				OK       *bool `json:"gpu_probe_ok"`
				TimedOut *bool `json:"gpu_probe_timed_out"`
			}
			if err := json.Unmarshal(env.D, &wire); err != nil {
				t.Fatal(err)
			}
			if wire.OK == nil || *wire.OK != (tc.err == nil) {
				t.Fatal("incorrect inventory success flag")
			}
			if tc.timeout {
				if wire.TimedOut == nil || !*wire.TimedOut {
					t.Fatal("inventory timeout missing from status")
				}
			} else if wire.TimedOut != nil {
				t.Fatal("unexpected timeout flag")
			}
		})
	}
}

type topoProber struct {
	gpu.FixedProber
	topo string
}

func (p *topoProber) Topology(context.Context) string { return p.topo }

func TestReportStatusEnrichesUnknownNUMAFromTopology(t *testing.T) {
	p := &topoProber{
		FixedProber: gpu.FixedProber{
			VendorName: "ascend",
			GPUs: []proto.GPUInfo{
				{Index: 0, Vendor: "ascend", ArchID: "950DT", NUMANode: -1, Healthy: true},
				{Index: 1, Vendor: "ascend", ArchID: "950DT", NUMANode: 2, Healthy: true},
			},
		},
		topo: "\tNPU0\tNPU1\tCPU Affinity\tNUMA Affinity\n" +
			"NPU0\t X \tUB\t0-31\t0\n" +
			"NPU1\tUB\t X \t32-63\t1\n",
	}
	ctrl := &nopRWC{}
	c := New(Credentials{NodeUUID: "node-1"}, nil, &inboundHandlers{}, p, slog.Default())
	c.ctrl = ctrl
	c.reportStatus(context.Background())

	var env proto.Envelope
	if err := json.Unmarshal(ctrl.BytesCopy(), &env); err != nil {
		t.Fatal(err)
	}
	var st proto.NodeStatus
	if err := json.Unmarshal(env.D, &st); err != nil {
		t.Fatal(err)
	}
	if len(st.GPUs) != 2 || st.GPUs[0].NUMANode != 0 || st.GPUs[1].NUMANode != 2 {
		t.Fatalf("GPUs = %+v, want NPU0=0 (enriched) and NPU1=2 (preserved)", st.GPUs)
	}
}
