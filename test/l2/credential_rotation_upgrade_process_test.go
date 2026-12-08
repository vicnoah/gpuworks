//go:build multiproc

package l2

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/auth"
)

// An agent batch upgrade that is under way while an operator rotates
// credentials — another node's token, an API key, the platform SSH key —
// finishes on both nodes; the node whose token was regenerated comes back
// with its new token and upgrades too. The in-process rows of the same
// matrix column are TestRotatingOneCredentialLeavesOtherBusinessesServing;
// agent self-upgrade replaces the running binary, so it is proven here with
// real processes.
//
//	go test -tags=multiproc -count=1 -v -timeout 20m ./test/l2/ -run '^TestAgentUpgradeFinishesWhileCredentialsRotate$'
func TestAgentUpgradeFinishesWhileCredentialsRotate(t *testing.T) {
	if runtime.GOOS != "linux" {
		if os.Getenv("GPUWORKS_TEST_STRICT") == "1" {
			t.Fatal("requires Linux self-upgrade")
		}
		t.Skip("requires Linux self-upgrade")
	}
	serverBin, oldAgent, dataDir := upgradeProcessBinaries(t)
	port := freePort(t)
	base := "http://127.0.0.1:" + port
	server := serverCommand(t, "upgrade-password", serverBin, "serve", "--addr", "127.0.0.1:"+port, "--data", dataDir)
	serverLog, err := os.Create(filepath.Join(t.TempDir(), "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer serverLog.Close()
	server.Stdout, server.Stderr = serverLog, serverLog
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer stopProcess(server)
	defer func() {
		if t.Failed() {
			raw, _ := os.ReadFile(serverLog.Name())
			t.Logf("server log:\n%s", raw)
		}
	}()
	waitHTTP(t, base+"/api/v1/healthz", serverHealthTimeout, func(r *http.Response) bool { return r.StatusCode == http.StatusUnauthorized })
	token := loginWithPassword(t, base, "upgrade-password")

	start := func(name, nodeToken, state string) (*exec.Cmd, string) {
		binary := filepath.Join(t.TempDir(), "gpuworks-agent")
		copyUpgradeBinary(t, oldAgent, binary)
		agent := exec.Command(binary, "run", "--server", base, "--token", nodeToken, "--state", state)
		agent.Env = append(os.Environ(), "GPUWORKS_FAKE_GPU=A100x1,24576", "GPUWORKS_RUNTIME_DRIVER=none", "GPUWORKS_LOG_LEVEL=warn")
		agent.Stdout, agent.Stderr = serverLog, serverLog
		if err := agent.Start(); err != nil {
			t.Fatal(err)
		}
		return agent, binary
	}
	var upgraded []string
	var binaries []string
	for i := range 2 {
		node, nodeToken := createNode(t, base, token, fmt.Sprintf("rotation-upgrade-%d", i))
		agent, binary := start(node.UUID, nodeToken, t.TempDir())
		defer stopProcess(agent)
		binaries = append(binaries, binary)
		upgraded = append(upgraded, node.UUID)
		waitNode(t, base, token, func(n processNode) bool { return n.UUID == node.UUID && n.State == "online" })
		waitAgentUpgradeEligible(t, base, token, node.UUID)
	}
	rotated, rotatedToken := createNode(t, base, token, "rotation-rotated")
	rotatedState := t.TempDir()
	rotatedAgent, _ := start(rotated.UUID, rotatedToken, rotatedState)
	defer func() { stopProcess(rotatedAgent) }()
	waitNode(t, base, token, func(n processNode) bool { return n.UUID == rotated.UUID && n.State == "online" })

	var key struct {
		Key string `json:"key"`
	}
	upgradeJSON(t, base, token, http.MethodPost, "/apikeys", map[string]string{"name": "revoked-mid-upgrade"}, http.StatusCreated, &key)

	var preview dto.AgentUpgradePreview
	upgradeJSON(t, base, token, http.MethodPost, "/agent-upgrades/preview", dto.AgentUpgradePreviewRequest{NodeUUIDs: upgraded}, http.StatusOK, &preview)
	if preview.Counts["eligible"] != 2 || preview.TargetVersion != upgradeTargetVersion {
		t.Fatalf("preview=%+v", preview)
	}
	var run dto.AgentUpgradeRun
	upgradeJSON(t, base, token, http.MethodPost, "/agent-upgrades", dto.AgentUpgradeCreateRequest{NodeUUIDs: preview.NodeUUIDs, ExpectedTargetVersion: preview.TargetVersion,
		ExpectedManifestFingerprint: preview.ManifestFingerprint, IdempotencyKey: "rotation-mid-upgrade"}, http.StatusAccepted, &run)

	// The rotations, while the batch runs: it has started on a node and
	// finished on neither when the first credential changes, and has still
	// not finished on both once the last has changed.
	inFlight := func(what string) {
		t.Helper()
		upgradeJSON(t, base, token, http.MethodGet, fmt.Sprintf("/agent-upgrades/%d", run.ID), nil, http.StatusOK, &run)
		if run.Counts.Succeeded >= 2 || run.Counts.Failed+run.Counts.Unconfirmed+run.Counts.Interrupted > 0 {
			t.Fatalf("the batch was not in flight %s: %+v", what, run)
		}
	}
	started := time.Now().Add(30 * time.Second)
	for {
		upgradeJSON(t, base, token, http.MethodGet, fmt.Sprintf("/agent-upgrades/%d", run.ID), nil, http.StatusOK, &run)
		if run.Counts.Active >= 1 || time.Now().After(started) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if run.Counts.Active < 1 || run.Counts.Succeeded != 0 {
		t.Fatalf("the batch had not started, or had already finished a node, before the rotations: %+v", run)
	}
	var regenerated struct {
		Token string `json:"token"`
	}
	upgradeJSON(t, base, token, http.MethodPost, "/nodes/"+rotated.UUID+"/token/regenerate", nil, http.StatusOK, &regenerated)
	if regenerated.Token == "" || regenerated.Token == rotatedToken {
		t.Fatalf("regenerated token %q", regenerated.Token)
	}
	models := func() int {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, base+"/v1/models", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key.Key)
		resp, err := processHTTPClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if status := models(); status != http.StatusOK {
		t.Fatalf("the API key before its revocation: /v1/models = %d", status)
	}
	upgradeJSON(t, base, token, http.MethodDelete, "/apikeys/"+auth.PrefixOf(key.Key), nil, http.StatusOK, nil)
	// The revoked key is refused at once: the rotation took effect.
	if status := models(); status != http.StatusUnauthorized {
		t.Fatalf("the revoked API key: /v1/models = %d", status)
	}
	var before, after struct {
		Fingerprint string `json:"fingerprint"`
	}
	upgradeJSON(t, base, token, http.MethodGet, "/ssh-key", nil, http.StatusOK, &before)
	upgradeJSON(t, base, token, http.MethodPost, "/ssh-key/rotate", nil, http.StatusOK, &after)
	if after.Fingerprint == "" || after.Fingerprint == before.Fingerprint {
		t.Fatalf("the platform SSH key rotated from %q to %q", before.Fingerprint, after.Fingerprint)
	}
	inFlight("once the credentials had rotated")

	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		upgradeJSON(t, base, token, http.MethodGet, fmt.Sprintf("/agent-upgrades/%d", run.ID), nil, http.StatusOK, &run)
		if run.Counts.Succeeded == 2 || run.Counts.Failed+run.Counts.Unconfirmed+run.Counts.Interrupted > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if run.Counts.Succeeded != 2 || run.Counts.Processed != 2 || run.Counts.Active != 0 {
		t.Fatalf("the batch across the rotation did not finish on both nodes: %+v", run)
	}
	for _, binary := range binaries {
		waitUpgradeConfirmed(t, binary)
	}

	// The rotated node's agent, still running with the old token and
	// retrying all through the batch, is not let back in: the node is offline
	// now, after the batch finished. With the new token it is, and then
	// upgrades as any node does.
	waitNode(t, base, token, func(n processNode) bool { return n.UUID == rotated.UUID && n.State == "offline" })
	stopProcess(rotatedAgent)
	var binary string
	rotatedAgent, binary = start(rotated.UUID, regenerated.Token, rotatedState)
	waitNode(t, base, token, func(n processNode) bool { return n.UUID == rotated.UUID && n.State == "online" })
	waitAgentUpgradeEligible(t, base, token, rotated.UUID)
	req, err := http.NewRequest(http.MethodPost, base+"/api/v1/nodes/"+rotated.UUID+"/upgrade", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := processHTTPClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted || !bytes.Contains(body, []byte("upgrading")) {
		t.Fatalf("upgrade of the rotated node = %d %s", resp.StatusCode, body)
	}
	waitUpgradeRunFromResponse(t, base, token, body)
	waitUpgradeConfirmed(t, binary)
}
