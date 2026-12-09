//go:build linux && dqlite && hamatrix

package cli

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// peerCopyBytes is the size of the weights the peer model copy moves: at
// 2 KiB/s about two minutes, through the work begun after it and the event.
const peerCopyBytes = 240 << 10

// modelSyncAcrossTheEvent is C7: a model held by the first node only is
// copied to the second at a rate that keeps the copy going through the
// event. The check requires the copy to land whole on the second node, the
// bytes the first holds, on one entry for that node; a copy the leadership
// change cut off may end retryable (download_required or failed, naming the
// node it copied from), and the operator's retry must then carry it through
// on the same entry (retryAllowed).
func (c *handoverCluster) modelSyncAcrossTheEvent(t *testing.T) func(t *testing.T) error {
	t.Helper()
	src, dst := c.agents[0], c.agents[1]
	var model struct {
		ID uint `json:"id"`
	}
	name := fmt.Sprintf("handover/sync-%d", time.Now().UnixNano())
	// browser_metadata keeps registration offline: no request to a hub.
	if err := c.retrySetup(t.Logf, http.MethodPost, "/api/v1/models", map[string]any{
		"source": "huggingface", "source_id": name, "revision": "main", "browser_metadata": true,
		"config_raw":   `{"model_type":"qwen3","num_hidden_layers":1,"hidden_size":256,"num_attention_heads":8,"num_key_value_heads":8,"max_position_embeddings":2048}`,
		"weight_bytes": peerCopyBytes,
	}, http.StatusCreated, &model, time.Minute); err != nil || model.ID == 0 {
		t.Fatalf("C7: create the model to copy: %v (id %d)", err, model.ID)
	}
	dir := filepath.Join(t.TempDir(), "sync-source")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	weights := bytes.Repeat([]byte("handover-peer-weight-"), peerCopyBytes/21+1)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"model_type":"qwen3"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "model.safetensors"), weights, 0o644); err != nil {
		t.Fatal(err)
	}
	c.api(t, http.MethodPost, fmt.Sprintf("/api/v1/models/%d/register-path", model.ID), map[string]string{"node_uuid": src.uuid, "path": dir}, http.StatusOK, nil)
	sync := fmt.Sprintf("/api/v1/models/%d/nodes/%s/sync", model.ID, dst.uuid)
	c.api(t, http.MethodPost, sync, map[string]any{"source_node": src.uuid, "rate_limit_kib_s": 2}, http.StatusAccepted, nil)
	accepted := time.Now()
	c.arm("C7", func() (string, error) {
		entries, err := c.modelEntries(model.ID, dst.uuid)
		if err != nil {
			return "", fmt.Errorf("read the peer model copy to %s: %w", dst.name, err)
		}
		state := ""
		if len(entries) == 1 {
			state = entries[0].State
		}
		// pending is written before the copy is handed to a node, so it
		// counts only as a copy not started yet: in flight within the grace.
		judged := state
		if judged == proto.MFPending {
			judged = ""
		}
		if err := transferInFlight(judged, accepted, proto.MFSyncing); err != nil {
			return "", fmt.Errorf("the peer model copy to %s: %w", dst.name, err)
		}
		return fmt.Sprintf("the peer model copy to %s is %q", dst.name, state), nil
	})
	return func(t *testing.T) error {
		var last, state string
		retries := 0
		var lastRetry time.Time
		// A retry keeps the copy's rate (the body-less retry the UI sends),
		// so each one gets another transfer's time.
		deadline := time.Now().Add(4 * time.Minute)
		for ; time.Now().Before(deadline); time.Sleep(2 * time.Second) {
			entries, err := c.modelEntries(model.ID, dst.uuid)
			if err != nil {
				last = err.Error()
				continue
			}
			if len(entries) > 1 {
				return fmt.Errorf("the model lists %s %d times: %+v", dst.name, len(entries), entries)
			}
			if len(entries) == 0 {
				state, last = "", "no entry for "+dst.name
				continue
			}
			n := entries[0]
			state = n.State
			last = fmt.Sprintf("%s %q (code %q)", n.State, n.Message, n.TransferErrorCode)
			switch n.State {
			case proto.MFPresent:
				copied, err := os.ReadFile(filepath.Join(n.Path, "model.safetensors"))
				if err != nil || !bytes.Equal(copied, weights) {
					return fmt.Errorf("the copy on %s holds %d bytes (%v), want the %d the source holds", dst.name, len(copied), err, len(weights))
				}
				return nil
			case proto.MFDownloadRequired, proto.MFFailed:
				if err := c.retryAllowed(retries, lastRetry); err != nil {
					return fmt.Errorf("the copy to %s ended %s %v", dst.name, last, err)
				}
				if n.SourceNodeUUID != src.uuid {
					return fmt.Errorf("the copy to %s ended %s naming source %q, want %s: the retry would not know where to copy from", dst.name, last, n.SourceNodeUUID, src.name)
				}
				t.Logf("C7: the copy cut off by a leadership change ended retryable (%s); retrying", last)
				lastRetry = time.Now()
				// The body-less retry the UI sends, from the recorded source.
				if err := c.retryUnavailable(http.MethodPost, sync, map[string]any{}, http.StatusAccepted, nil, time.Minute); err != nil {
					return fmt.Errorf("retry the copy: %w", err)
				}
				retries++
				deadline = deadline.Add(peerCopyBytes / (2 << 10) * time.Second)
			case proto.MFCanceled:
				return fmt.Errorf("the copy to %s ended %s", dst.name, last)
			}
		}
		return fmt.Errorf("the copy to %s did not land in time (%d retries): %s (state %q)", dst.name, retries, last, state)
	}
}

// modelEntry is a node's entry in a model's detail, as the API lists it.
type modelEntry struct {
	NodeUUID          string `json:"node_uuid"`
	State             string `json:"state"`
	Path              string `json:"path"`
	Message           string `json:"message"`
	TransferErrorCode string `json:"transfer_error_code"`
	SourceNodeUUID    string `json:"source_node_uuid"`
}

// modelEntries are model id's entries for node.
func (c *handoverCluster) modelEntries(id uint, node string) ([]modelEntry, error) {
	var got struct {
		Nodes []modelEntry `json:"nodes"`
	}
	if err := c.try(http.MethodGet, fmt.Sprintf("/api/v1/models/%d", id), nil, http.StatusOK, &got); err != nil {
		return nil, err
	}
	var mine []modelEntry
	for _, n := range got.Nodes {
		if n.NodeUUID == node {
			mine = append(mine, n)
		}
	}
	return mine, nil
}
