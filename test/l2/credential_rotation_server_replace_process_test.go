//go:build multiproc

package l2

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/testenv/apiwire"
)

// Credentials rotated on a server stay rotated when the server upgrades
// itself from the console and when it restarts from the console, and the
// businesses that did not depend on them carry on through both: the
// regenerated node token refuses the old one and admits the new one, the
// revoked API key stays refused and the kept one served, the platform SSH
// key is the rotated one, and the node whose token did not change comes back
// on its own. The in-process rows of the same matrix column are
// TestRotatingOneCredentialLeavesOtherBusinessesServing; replacing and
// restarting the server process needs real processes.
//
//	go test -tags=multiproc -count=1 -v -timeout 20m ./test/l2/ -run '^TestServerUpgradeAndRestartKeepRotatedCredentials$'
func TestServerUpgradeAndRestartKeepRotatedCredentials(t *testing.T) {
	archive := releasePackage(t, "v1.2.4", readFileAt(t, buildServerRelease(t, "v1.2.4")))
	fx := installControlPlane(t, "v1.2.3")
	s := supervise(t, fx)
	assertHealthVersion(t, fx.base, "v1.2.3")
	token := loginWithPassword(t, fx.base, controlPlanePassword)
	agentBin := buildBinary(t, "./cmd/gpuworks-agent")
	dir := t.TempDir()

	// startAgent runs an agent with nodeToken and returns the file it logs
	// to.
	startAgent := func(name, nodeToken, state string) (*exec.Cmd, string) {
		t.Helper()
		logPath := filepath.Join(dir, name+".log")
		logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		agent := exec.Command(agentBin, "run", "--server", fx.base, "--token", nodeToken, "--state", state)
		agent.Env = append(os.Environ(), "GPUWORKS_FAKE_GPU=A100x1,24576", "GPUWORKS_RUNTIME_DRIVER=none", "GPUWORKS_LOG_LEVEL=warn")
		agent.Stdout, agent.Stderr = logFile, logFile
		if err := agent.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			stopProcess(agent)
			logFile.Close()
			if t.Failed() {
				raw, _ := os.ReadFile(logPath)
				t.Logf("agent %s log:\n%s", name, raw)
			}
		})
		return agent, logPath
	}
	nodeState := func(uuid string) string {
		t.Helper()
		return waitNode(t, fx.base, token, func(n processNode) bool { return n.UUID == uuid }).State
	}
	online := func(uuid string) {
		t.Helper()
		waitNode(t, fx.base, token, func(n processNode) bool { return n.UUID == uuid && n.State == "online" })
	}
	// served holds that the server process answering now has a session
	// with the node: a node's row still reads online right after a server
	// stops, so only a call that goes to the agent tells.
	served := func(uuid, when string) {
		t.Helper()
		deadline := time.Now().Add(serverHealthTimeout)
		for {
			req, err := http.NewRequest(http.MethodGet, fx.base+"/api/v1/nodes/"+uuid+"/fs?path=/", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := processHTTPClient.Do(req)
			status := 0
			if err == nil {
				status = resp.StatusCode
				resp.Body.Close()
			}
			if status == http.StatusOK {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("node %s answered no call through the server %s: last status %d, %v", uuid, when, status, err)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	// refusedSince holds that the server refused a token with prefix, for a
	// bad token, after since.
	refusedSince := func(prefix string, since time.Time, when string) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			req, err := http.NewRequest(http.MethodGet, fx.base+"/api/v1/agent/rejects", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := processHTTPClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var rejects []struct {
				TokenPrefix string    `json:"token_prefix"`
				Reason      string    `json:"reason"`
				At          time.Time `json:"at"`
			}
			err = apiwire.ReadList(resp.Body, &rejects)
			resp.Body.Close()
			if err != nil {
				t.Fatalf("decode /agent/rejects: %v", err)
			}
			for _, r := range rejects {
				if r.TokenPrefix == prefix && r.Reason == proto.RejectBadToken && r.At.After(since) {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("the server did not refuse the regenerated node's old token %s: %+v", when, rejects)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	steady, steadyToken := createNode(t, fx.base, token, "rotation-steady")
	startAgent("steady", steadyToken, t.TempDir())
	online(steady.UUID)
	rotated, oldToken := createNode(t, fx.base, token, "rotation-rotated")
	rotatedState := t.TempDir()
	rotatedAgent, _ := startAgent("rotated-old", oldToken, rotatedState)
	online(rotated.UUID)

	keys := map[string]string{}
	for _, name := range []string{"kept", "revoked"} {
		var key struct {
			Key string `json:"key"`
		}
		upgradeJSON(t, fx.base, token, http.MethodPost, "/apikeys", map[string]string{"name": name}, http.StatusCreated, &key)
		keys[name] = key.Key
	}
	models := func(key string) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, fx.base+"/v1/models", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := processHTTPClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for name, key := range keys {
		if status := models(key); status != http.StatusOK {
			t.Fatalf("API key %s before the rotation: /v1/models = %d", name, status)
		}
	}

	// The rotations.
	var regenerated struct {
		Token string `json:"token"`
	}
	upgradeJSON(t, fx.base, token, http.MethodPost, "/nodes/"+rotated.UUID+"/token/regenerate", nil, http.StatusOK, &regenerated)
	if regenerated.Token == "" || regenerated.Token == oldToken {
		t.Fatalf("regenerated token %q", regenerated.Token)
	}
	waitNode(t, fx.base, token, func(n processNode) bool { return n.UUID == rotated.UUID && n.State == "offline" })
	stopProcess(rotatedAgent)
	upgradeJSON(t, fx.base, token, http.MethodDelete, "/apikeys/"+auth.PrefixOf(keys["revoked"]), nil, http.StatusOK, nil)
	if status := models(keys["revoked"]); status != http.StatusUnauthorized {
		t.Fatalf("the revoked API key: /v1/models = %d", status)
	}
	var before, rotatedKey struct {
		Fingerprint string `json:"fingerprint"`
	}
	upgradeJSON(t, fx.base, token, http.MethodGet, "/ssh-key", nil, http.StatusOK, &before)
	upgradeJSON(t, fx.base, token, http.MethodPost, "/ssh-key/rotate", nil, http.StatusOK, &rotatedKey)
	if rotatedKey.Fingerprint == "" || rotatedKey.Fingerprint == before.Fingerprint {
		t.Fatalf("the platform SSH key rotated from %q to %q", before.Fingerprint, rotatedKey.Fingerprint)
	}

	// kept holds what the rotation changed and what it left, on whichever
	// server process answers now.
	kept := func(when string) {
		t.Helper()
		served(steady.UUID, when)
		if status := models(keys["revoked"]); status != http.StatusUnauthorized {
			t.Fatalf("the revoked API key %s: /v1/models = %d", when, status)
		}
		if status := models(keys["kept"]); status != http.StatusOK {
			t.Fatalf("the kept API key %s: /v1/models = %d", when, status)
		}
		var key struct {
			Fingerprint string `json:"fingerprint"`
		}
		upgradeJSON(t, fx.base, token, http.MethodGet, "/ssh-key", nil, http.StatusOK, &key)
		if key.Fingerprint != rotatedKey.Fingerprint {
			t.Fatalf("the platform SSH key %s is %q, rotated to %q", when, key.Fingerprint, rotatedKey.Fingerprint)
		}
		// An agent still holding the old token is refused for it.
		since := time.Now()
		oldAgent, _ := startAgent("rotated-old-"+strings.ReplaceAll(when, " ", "-"), oldToken, t.TempDir())
		refusedSince(oldToken[:8], since, when)
		stopProcess(oldAgent)
		if state := nodeState(rotated.UUID); state == "online" {
			t.Fatalf("the rotated node is online with its old token %s", when)
		}
	}

	// The console upgrade replaces the server process with a newer release.
	status, body := consoleUpload(t, fx.base, token, archive)
	if status != http.StatusAccepted || !strings.Contains(body, `"from":"v1.2.3","to":"v1.2.4"`) {
		t.Fatalf("upload = %d %s", status, body)
	}
	assertHealthVersion(t, fx.base, "v1.2.4")
	if entries := waitForHistory(t, fx.dir, 2, 45*time.Second); len(entries) != 2 || entries[1].Result != "ok" {
		t.Fatalf("install history = %+v", entries)
	}
	token = loginWithPassword(t, fx.base, controlPlanePassword)
	kept("after the console upgrade")

	// The console restart starts the server process again.
	starts := s.startCount()
	upgradeJSON(t, fx.base, token, http.MethodPost, "/server/restart", nil, http.StatusAccepted, nil)
	deadline := time.Now().Add(45 * time.Second)
	for s.startCount() == starts {
		if time.Now().After(deadline) {
			t.Fatalf("the console restart did not start the server again: %d starts", s.startCount())
		}
		time.Sleep(100 * time.Millisecond)
	}
	assertHealthVersion(t, fx.base, "v1.2.4")
	token = loginWithPassword(t, fx.base, controlPlanePassword)
	kept("after the console restart")

	// With the new token the rotated node is let in.
	startAgent("rotated-new", regenerated.Token, rotatedState)
	online(rotated.UUID)
}
