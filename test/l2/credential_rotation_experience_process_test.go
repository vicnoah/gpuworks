//go:build multiproc

package l2

import (
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/testenv/apiwire"
)

// The experience environment a server runs beside its console keeps serving
// while the server's credentials rotate — a node token, an API key, the
// platform SSH key — and its own operations work afterwards: its console
// session from before the rotation still answers, its simulated nodes stay
// online, its password is the one it had, and rotating that password and
// resetting the environment still work. The in-process rows of the same
// matrix column are TestRotatingOneCredentialLeavesOtherBusinessesServing;
// the environment is a process the server starts, so it is proven here.
//
//	go test -tags=multiproc -count=1 -v -timeout 20m ./test/l2/ -run '^TestExperienceEnvironmentServesAcrossCredentialRotation$'
func TestExperienceEnvironmentServesAcrossCredentialRotation(t *testing.T) {
	serverBin := buildBinary(t, "./cmd/gpuworks")
	agentBin := buildBinary(t, "./cmd/gpuworks-agent")
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	port := experienceFreePorts(t)
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	expBase := "http://127.0.0.1:" + strconv.Itoa(port+10)
	serverLog := filepath.Join(dir, "server.log")
	logFile, err := os.Create(serverLog)
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	server := serverCommand(t, "rotation-password", serverBin, "serve", "--addr", "127.0.0.1:"+strconv.Itoa(port), "--data", dataDir)
	server.Stdout, server.Stderr = logFile, logFile
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer stopProcess(server)
	defer func() {
		if t.Failed() {
			raw, _ := os.ReadFile(serverLog)
			t.Logf("server log:\n%s", raw)
			exp, _ := os.ReadFile(filepath.Join(dataDir, "experience", "experience.log"))
			t.Logf("experience log:\n%s", exp)
		}
	}()
	waitHTTP(t, base+"/api/v1/healthz", serverHealthTimeout, func(r *http.Response) bool { return r.StatusCode == http.StatusUnauthorized }, serverLog)
	token := loginWithPassword(t, base, "rotation-password")

	var status struct {
		Enabled  bool   `json:"enabled"`
		Ready    bool   `json:"ready"`
		Port     int    `json:"port"`
		Password string `json:"password"`
		Error    string `json:"error"`
	}
	readStatus := func() {
		t.Helper()
		upgradeJSON(t, base, token, http.MethodGet, "/experience", nil, http.StatusOK, &status)
	}
	waitReady := func(what string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Minute)
		for readStatus(); !status.Ready; readStatus() {
			if !status.Enabled || time.Now().After(deadline) {
				t.Fatalf("the experience environment %s: %+v", what, status)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	upgradeJSON(t, base, token, http.MethodPut, "/experience/enabled", map[string]bool{"enabled": true}, http.StatusOK, &status)
	waitReady("did not come up")
	if status.Port != port+10 || status.Password == "" {
		t.Fatalf("the experience environment = %+v", status)
	}
	password := status.Password
	session := loginWithPassword(t, expBase, password)
	// allOnline waits until the environment lists its simulated nodes and
	// every one of them is online, and returns their UUIDs.
	allOnline := func(what string) []string {
		t.Helper()
		deadline := time.Now().Add(serverHealthTimeout)
		for {
			uuids, offline := experienceNodes(t, expBase, session)
			if len(uuids) > 0 && offline == 0 {
				return uuids
			}
			if time.Now().After(deadline) {
				t.Fatalf("the experience environment's nodes %s: %d listed, %d not online", what, len(uuids)+offline, offline)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	nodesBefore := allOnline("before the rotation")

	// The server's own node and API key, and their rotation.
	node, nodeToken := createNode(t, base, token, "rotation-node")
	agent := exec.Command(agentBin, "run", "--server", base, "--token", nodeToken, "--state", t.TempDir())
	agent.Env = append(os.Environ(), "GPUWORKS_FAKE_GPU=A100x1,24576", "GPUWORKS_RUNTIME_DRIVER=none", "GPUWORKS_LOG_LEVEL=warn")
	agent.Stdout, agent.Stderr = logFile, logFile
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	defer stopProcess(agent)
	waitNode(t, base, token, func(n processNode) bool { return n.UUID == node.UUID && n.State == "online" })
	var key struct {
		Key string `json:"key"`
	}
	upgradeJSON(t, base, token, http.MethodPost, "/apikeys", map[string]string{"name": "revoked"}, http.StatusCreated, &key)

	var regenerated struct {
		Token string `json:"token"`
	}
	upgradeJSON(t, base, token, http.MethodPost, "/nodes/"+node.UUID+"/token/regenerate", nil, http.StatusOK, &regenerated)
	waitNode(t, base, token, func(n processNode) bool { return n.UUID == node.UUID && n.State == "offline" })
	upgradeJSON(t, base, token, http.MethodDelete, "/apikeys/"+auth.PrefixOf(key.Key), nil, http.StatusOK, nil)
	var before, rotated struct {
		Fingerprint string `json:"fingerprint"`
	}
	upgradeJSON(t, base, token, http.MethodGet, "/ssh-key", nil, http.StatusOK, &before)
	upgradeJSON(t, base, token, http.MethodPost, "/ssh-key/rotate", nil, http.StatusOK, &rotated)
	if rotated.Fingerprint == "" || rotated.Fingerprint == before.Fingerprint {
		t.Fatalf("the platform SSH key rotated from %q to %q", before.Fingerprint, rotated.Fingerprint)
	}

	// The environment carried on: the same process and password, the
	// session from before answers, its nodes are still online.
	readStatus()
	if !status.Enabled || !status.Ready || status.Password != password || status.Error != "" {
		t.Fatalf("the experience environment after the rotation = %+v, password before %q", status, password)
	}
	upgradeJSON(t, expBase, session, http.MethodGet, "/auth/me", nil, http.StatusOK, nil)
	if after := allOnline("after the rotation"); !slices.Equal(after, nodesBefore) {
		t.Fatalf("the simulated nodes online after the rotation are %v, before %v", after, nodesBefore)
	}

	// Its own operations work afterwards.
	upgradeJSON(t, base, token, http.MethodPost, "/experience/password", nil, http.StatusOK, &status)
	if status.Password == "" || status.Password == password {
		t.Fatalf("the experience password rotated from %q to %q", password, status.Password)
	}
	password = status.Password
	session = loginWithPassword(t, expBase, password)
	upgradeJSON(t, base, token, http.MethodPost, "/experience/reset", nil, http.StatusOK, &status)
	waitReady("did not come back after its reset")
	if status.Password != password {
		t.Fatalf("the reset changed the experience password from %q to %q", password, status.Password)
	}
	session = loginWithPassword(t, expBase, password)
	allOnline("after its reset")

	// Switched off, it stops before the server does.
	upgradeJSON(t, base, token, http.MethodPut, "/experience/enabled", map[string]bool{"enabled": false}, http.StatusOK, &status)
	if status.Enabled {
		t.Fatalf("the experience environment after switching it off = %+v", status)
	}
	if c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port+10), time.Second); err == nil {
		c.Close()
		t.Fatal("the experience console still answers after it was switched off")
	}
}

// experienceFreePorts finds a port free for the server whose experience
// port, ten above, is free too.
func experienceFreePorts(t *testing.T) int {
	t.Helper()
	for range 50 {
		port, err := strconv.Atoi(freePort(t))
		if err != nil {
			t.Fatal(err)
		}
		if l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port+10)); err == nil {
			l.Close()
			return port
		}
	}
	t.Fatal("no free port pair for the server and its experience environment")
	return 0
}

// experienceNodes lists the experience console's nodes: the sorted UUIDs of
// the online ones and how many are not online. An unanswered list is none.
func experienceNodes(t *testing.T, base, token string) (online []string, offline int) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+"/api/v1/nodes", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := processHTTPClient.Do(req)
	if err != nil {
		return nil, 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, 0
	}
	var nodes []processNode
	if err := apiwire.ReadList(resp.Body, &nodes); err != nil {
		t.Fatalf("decode the experience nodes: %v", err)
	}
	for _, n := range nodes {
		if n.State == "online" {
			online = append(online, n.UUID)
		} else {
			offline++
		}
	}
	slices.Sort(online)
	return online, offline
}
