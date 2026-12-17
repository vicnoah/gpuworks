package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Closed reason codes reported by a Kubernetes DaemonSet agent when local
// startup detects an existing host-installed agent or held state-directory lock.
const (
	ConflictReasonHostAgentConf  = "host_agent_conf"
	ConflictReasonStateDirLocked = "state_dir_locked"
	// HostAgentConflictCode is the stable machine-readable first line written
	// to /dev/termination-log on startup host-agent / state-dir conflicts so
	// tooling can recognize the refusal without parsing English error prose.
	HostAgentConflictCode = "HOST_AGENT_CONFLICT"
)

const conflictReportTimeout = 5 * time.Second

// ReportConflict sends a best-effort startup conflict report to the GPUWorks
// control plane (POST /api/v1/kube/conflict) authenticated by the cluster's
// enrollment token. It creates no node record and carries only a closed reason
// enum so the console can surface the conflict without inspecting pod logs.
func ReportConflict(ctx context.Context, httpc *http.Client, serverURL, enrollToken, nodeName, reason string) error {
	serverURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	enrollToken = strings.TrimSpace(enrollToken)
	nodeName = strings.TrimSpace(nodeName)
	reason = strings.TrimSpace(reason)
	if serverURL == "" || enrollToken == "" || nodeName == "" || reason == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, conflictReportTimeout)
	defer cancel()

	body, err := json.Marshal(map[string]string{
		"token":     enrollToken,
		"node_name": nodeName,
		"reason":    reason,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL+"/api/v1/kube/conflict", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if httpc == nil {
		httpc = &http.Client{Timeout: conflictReportTimeout}
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return fmt.Errorf("report conflict to %s: %w", serverURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK {
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return fmt.Errorf("report conflict to %s: HTTP %d: %s", serverURL, resp.StatusCode, strings.TrimSpace(string(raw)))
}
