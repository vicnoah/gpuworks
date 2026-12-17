package conn

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/gpu"
	"gpuworks.ai/gpuworks/internal/proto"
)

// statusReports decodes every status.node the connection wrote so far.
func statusReports(t *testing.T, ctrl *nopRWC) []proto.NodeStatus {
	t.Helper()
	var reports []proto.NodeStatus
	decoder := json.NewDecoder(bytes.NewReader(ctrl.BytesCopy()))
	for decoder.More() {
		var envelope proto.Envelope
		if err := decoder.Decode(&envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.T != proto.TStatusNode {
			continue
		}
		var status proto.NodeStatus
		if err := json.Unmarshal(envelope.D, &status); err != nil {
			t.Fatal(err)
		}
		reports = append(reports, status)
	}
	return reports
}

func waitStatusReports(t *testing.T, ctx context.Context, ctrl *nopRWC, n int) []proto.NodeStatus {
	t.Helper()
	for {
		if reports := statusReports(t, ctrl); len(reports) >= n {
			return reports
		}
		select {
		case <-ctx.Done():
			t.Fatalf("fewer than %d status reports: %+v", n, statusReports(t, ctrl))
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// A connection's first status report carries the GPUs without waiting for
// the image inventory, however long that takes (a udocker node on one vCPU
// took minutes, past the time a new node is given to come online); the full
// report, images included, follows right behind it.
func TestFirstStatusReportDoesNotWaitForImageInventory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h := &heldImageSnapshot{inboundHandlers: &inboundHandlers{}, present: true, started: make(chan struct{}), release: make(chan struct{})}
	ctrl := &nopRWC{}
	prober := &gpu.FixedProber{VendorName: "test", GPUs: []proto.GPUInfo{{Index: 0, Name: "card"}}}
	c := &Conn{handlers: h, ctrl: ctrl, log: slog.Default(), prober: prober}

	c.deferImageInventory()
	c.requestStatus(ctx)
	first := waitStatusReports(t, ctx, ctrl, 1)[0]
	if len(first.GPUs) != 1 || first.GPUProbeOK == nil || !*first.GPUProbeOK {
		t.Fatalf("first report lacks the GPUs: %+v", first)
	}
	if first.Images != nil || first.PathUsage != nil {
		t.Fatalf("first report carried the inventory: images=%+v paths=%+v", first.Images, first.PathUsage)
	}
	// The follow-up is already collecting, held inside the inventory.
	select {
	case <-h.started:
	case <-ctx.Done():
		t.Fatal("no full report followed the first one")
	}
	close(h.release)
	reports := waitStatusReports(t, ctx, ctrl, 2)
	full := reports[1]
	if len(full.Images) != 1 || full.Images[0].ImageRef != "owned:test" || !full.Images[0].Present || len(full.PathUsage) != 1 || len(full.GPUs) != 1 {
		t.Fatalf("full report = %+v", full)
	}

	// Only the connection's first report is deferred: the next one, like the
	// periodic ones, carries the inventory and asks for nothing more.
	for statusCollecting(c) {
		select {
		case <-ctx.Done():
			t.Fatal("status collection did not finish")
		case <-time.After(5 * time.Millisecond):
		}
	}
	h.started = nil
	c.reportStatus(ctx)
	reports = statusReports(t, ctrl)
	if len(reports) != 3 || len(reports[2].Images) != 1 {
		t.Fatalf("later report = %+v", reports)
	}
	if statusCollecting(c) {
		t.Fatal("an undeferred report requested another")
	}
}

func statusCollecting(c *Conn) bool {
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	return c.statusRunning || c.statusTrailing
}
