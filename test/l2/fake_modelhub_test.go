//go:build multiproc

package l2

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const fakeHubRepo = "gpuworks-fixture/tiny-qwen3"

// TestFakeModelHubServesRegistrationAndDownload is
// l2-fake-modelhub-download-onenode: the test-only fake-modelhub binary,
// seeded and serving as its own process, stands in for both Hugging Face and
// ModelScope through site rules. The management node registers its model
// from each site, pinned to the hub's commit, and a real agent process
// downloads every file byte for byte.
//
//	go test -tags=multiproc -run TestFakeModelHubServesRegistrationAndDownload -timeout 10m ./test/l2/
func TestFakeModelHubServesRegistrationAndDownload(t *testing.T) {
	ensureEmbeddedAgentFor(t, runtime.GOARCH)
	serverBin := buildBinary(t, "./cmd/gpuworks")
	agentBin := buildBinary(t, "./cmd/gpuworks-agent")
	hubBin := buildBinary(t, "./test/fake-modelhub")

	hubRoot := t.TempDir()
	if out, err := exec.Command(hubBin, "seed", "--root", hubRoot).CombinedOutput(); err != nil {
		t.Fatalf("seed: %v\n%s", err, out)
	}
	hubURL, commit := startFakeModelHub(t, hubBin, hubRoot)

	port := freePort(t)
	base := "http://127.0.0.1:" + port
	serverLogPath := filepath.Join(t.TempDir(), "server.log")
	serverLog, err := os.Create(serverLogPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverLog.Close() })
	server := serverCommand(t, "multiproc-password", serverBin, "serve", "--config", loopbackOutboundConfig(t), "--addr", "127.0.0.1:"+port, "--data", t.TempDir())
	server.Stdout, server.Stderr = serverLog, serverLog
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopProcess(server) })
	waitHTTP(t, base+"/api/v1/healthz", serverHealthTimeout, func(response *http.Response) bool {
		return response.StatusCode == http.StatusUnauthorized
	}, serverLogPath)
	adminToken := login(t, base)

	// The setting a real-host run configures: one site rule per hub, both
	// pointing at the fake, used by the management node too.
	for _, site := range []string{"https://huggingface.co", "https://modelscope.cn"} {
		rule, _ := json.Marshal(map[string]any{"match": site, "endpoints": []string{hubURL}, "allow_upstream": false, "control_plane": true})
		decodeAuthedPost(t, base, adminToken, "/api/v1/pull/source-rules", rule, http.StatusCreated, nil)
	}

	seed, nodeToken := createNode(t, base, adminToken, "fake-modelhub")
	agentState := filepath.Join(t.TempDir(), "agent-state")
	agentLogPath := filepath.Join(t.TempDir(), "agent.log")
	agentLog, err := os.Create(agentLogPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agentLog.Close() })
	agent := exec.Command(agentBin, "run", "--server", base, "--token", nodeToken, "--state", agentState)
	agent.Env = append(os.Environ(),
		"GPUWORKS_FAKE_GPU=A100x1,81920",
		"GPUWORKS_FAKE_RUNTIME_RECORD="+filepath.Join(t.TempDir(), "workload.json"),
		"GPUWORKS_LOG_LEVEL=warn",
	)
	agent.Stdout, agent.Stderr = agentLog, agentLog
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopProcess(agent) })
	node := waitNode(t, base, adminToken, func(candidate processNode) bool {
		return candidate.UUID == seed.UUID && candidate.State == "online" && candidate.GPUCount == 1
	})

	want := seededDigests(t, filepath.Join(hubRoot, filepath.FromSlash(fakeHubRepo)))
	for _, source := range []string{"huggingface", "modelscope"} {
		registerBody, _ := json.Marshal(map[string]any{"source": source, "source_id": fakeHubRepo, "name": "fake-hub-" + source})
		var model struct {
			ID             uint            `json:"id"`
			Arch           string          `json:"arch"`
			Revision       string          `json:"revision"`
			MetadataNotice json.RawMessage `json:"metadata_notice"`
		}
		decodeAuthedPost(t, base, adminToken, "/api/v1/models", registerBody, http.StatusCreated, &model)
		if model.Arch != "Qwen3ForCausalLM" || model.Revision != commit || len(model.MetadataNotice) != 0 {
			t.Fatalf("%s registration = %+v, want the hub's architecture pinned to commit %s", source, model, commit)
		}
		downloadBody, _ := json.Marshal(map[string]string{"node_uuid": node.UUID})
		decodeAuthedPost(t, base, adminToken, fmt.Sprintf("/api/v1/models/%d/download", model.ID), downloadBody, http.StatusAccepted, nil)
		if presence := waitModelPresence(t, base, adminToken, model.ID, node.UUID, 2*time.Minute); presence.State != "present" {
			agentOutput, _ := os.ReadFile(agentLogPath)
			t.Fatalf("%s presence = %+v\n%s", source, presence, agentOutput)
		}
		dirs, _ := filepath.Glob(filepath.Join(agentState, "models", source, "*tiny-qwen3*"))
		if len(dirs) != 1 {
			t.Fatalf("%s model directories = %v, want one", source, dirs)
		}
		got := seededDigests(t, dirs[0])
		for path, digest := range want {
			if got[path] != digest {
				t.Fatalf("%s downloaded %s = %q, want %s (downloaded %v)", source, path, got[path], digest, got)
			}
		}
	}
}

// startFakeModelHub runs the hub on a free port and returns its address and
// the commit it reports for the seeded repository.
func startFakeModelHub(t *testing.T, bin, root string) (string, string) {
	t.Helper()
	// LFS files on a second listener, so downloads follow a redirect to
	// another host as they do from the Hub to its CDN.
	hub := exec.Command(bin, "serve", "--root", root, "--listen", "127.0.0.1:0", "--lfs-listen", "127.0.0.1:0")
	stdout, err := hub.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	hub.Stderr = os.Stderr
	if err := hub.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopProcess(hub) })
	var commit string
	address := waitServing(t, stdout, func(fields []string) {
		if len(fields) >= 4 && fields[0] == "repository" && fields[1] == fakeHubRepo && fields[2] == "commit" {
			commit = fields[3]
		}
	})
	if commit == "" {
		t.Fatalf("the hub did not report a commit for %s", fakeHubRepo)
	}
	return address, commit
}

// waitServing reads a fixture's stdout until its "serving <address>" line,
// handing each earlier line's fields to seen, and keeps draining it after.
func waitServing(t *testing.T, stdout io.Reader, seen func([]string)) string {
	t.Helper()
	lines := bufio.NewScanner(stdout)
	served := make(chan string, 1)
	go func() {
		defer close(served)
		for lines.Scan() {
			fields := strings.Fields(lines.Text())
			if len(fields) == 2 && fields[0] == "serving" {
				served <- fields[1]
				for lines.Scan() {
				}
				return
			}
			seen(fields)
		}
	}()
	select {
	case address, ok := <-served:
		if !ok {
			t.Fatalf("the fixture exited before serving: %v", lines.Err())
		}
		return address
	case <-time.After(30 * time.Second):
		t.Fatal("the fixture did not start serving within 30s")
	}
	return ""
}

// seededDigests maps each file under dir (hidden directories aside) to its
// sha256.
func seededDigests(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != dir && strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		sum := sha256.Sum256(raw)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
