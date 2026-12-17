package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	agentapp "gpuworks.ai/gpuworks/internal/agent/app"
	"gpuworks.ai/gpuworks/internal/agent/runtime/kube"
	"gpuworks.ai/gpuworks/internal/agent/runtime/kube/kubeapi"
	"gpuworks.ai/gpuworks/internal/agent/runtime/kube/kubeapi/kubefake"
	"gpuworks.ai/gpuworks/internal/agentconf"
)

func setupKubeConflictPod(t *testing.T) (*kubefake.Server, string) {
	t.Helper()
	t.Setenv("GPUWORKS_KUBE_ENROLL_TOKEN", "cluster-enroll-tok")
	t.Setenv("GPUWORKS_KUBE_NODE_NAME", "gpu-node-1")
	t.Setenv("GPUWORKS_KUBE_NAMESPACE", "gpuworks-system")
	t.Setenv("GPUWORKS_KUBE_POD_NAME", "gpuworks-agent-p0")

	k := kubefake.New(t, "gpuworks-system", "gpu-node-1")
	pod := kubeapi.Pod{
		Metadata: kubeapi.ObjectMeta{Name: "gpuworks-agent-p0"},
		Spec:     kubeapi.PodSpec{Containers: []kubeapi.Container{{Name: "agent", Image: "gpuworks/gpuworks-agent:v1"}}},
	}
	if err := k.Client().Create(context.Background(), kubeapi.PodsPath("gpuworks-system"), pod, nil); err != nil {
		t.Fatal(err)
	}
	oldClient := kubeInClusterClient
	kubeInClusterClient = func() (*kubeapi.Client, error) { return k.Client(), nil }
	t.Cleanup(func() { kubeInClusterClient = oldClient })

	oldRunCLIsOnHost := kubeRunCLIsOnHost
	kubeRunCLIsOnHost = func() {}
	t.Cleanup(func() { kubeRunCLIsOnHost = oldRunCLIsOnHost })

	termLog := filepath.Join(t.TempDir(), "termination-log")
	oldTerm := terminationLogPath
	terminationLogPath = termLog
	t.Cleanup(func() { terminationLogPath = oldTerm })
	return k, termLog
}

// TestKubeDaemonSetRefusesHostInstalledAgentConf verifies the GWKS-853 P0 fix:
// when a node was previously added manually (leaving gpuworks-agent.conf with
// a standalone node TOKEN in /opt/gpuworks) and then imported as a Kubernetes
// cluster DaemonSet sharing that state directory, the DaemonSet agent must
// refuse to start instead of silently inheriting the manual node's token.
func TestKubeDaemonSetRefusesHostInstalledAgentConf(t *testing.T) {
	k, termLog := setupKubeConflictPod(t)
	var reported []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/kube/conflict" {
			http.NotFound(w, r)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		reported = append(reported, body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	state := t.TempDir()
	const manualSecret = "manual-node-secret-token-do-not-reuse"
	if err := agentconf.Write(state, agentconf.Config{
		Server: srv.URL,
		Token:  manualSecret,
	}); err != nil {
		t.Fatal(err)
	}

	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	l := newLaunchFlags(fs)
	if err := fs.Parse([]string{"--server", srv.URL, "--state", state, "--driver", "kube"}); err != nil {
		t.Fatal(err)
	}

	conf, _, _, err := resolveRunConfig(discardLog(), l, os.Getenv)
	if !errors.Is(err, errKubeHostAgentConfig) {
		t.Fatalf("resolveRunConfig = conf %+v, err %v; want errKubeHostAgentConfig", conf, err)
	}
	if len(reported) != 1 || reported[0]["reason"] != kube.ConflictReasonHostAgentConf || reported[0]["node_name"] != "gpu-node-1" || reported[0]["token"] != "cluster-enroll-tok" {
		t.Fatalf("control-plane conflict reports = %+v, want one host_agent_conf report", reported)
	}
	if conf.Token != "" {
		t.Fatalf("conf.Token = %q, must not inherit the standalone token", conf.Token)
	}
	if strings.Contains(err.Error(), manualSecret) {
		t.Fatalf("error leaked manual token: %q", err.Error())
	}
	if !strings.Contains(err.Error(), agentconf.Path(state)) ||
		!strings.Contains(err.Error(), "gpuworks-agent uninstall") ||
		!strings.Contains(err.Error(), "delete "+agentconf.Path(state)+" directly") ||
		!strings.Contains(err.Error(), "delete the cluster entry and recreate it with a separate state directory") {
		t.Fatalf("error = %q, want config path, uninstall guidance, direct delete fallback, and recreate guidance", err.Error())
	}

	gotTerm, readErr := os.ReadFile(termLog)
	if readErr != nil {
		t.Fatalf("read termination log: %v", readErr)
	}
	if !strings.HasPrefix(string(gotTerm), kube.HostAgentConflictCode+"\n") || !strings.Contains(string(gotTerm), agentconf.FileName) || strings.Contains(string(gotTerm), manualSecret) {
		t.Fatalf("termination log = %q, want %s prefix and conflict explanation without secret", string(gotTerm), kube.HostAgentConflictCode)
	}

	evs := k.Events("gpuworks-system")
	if len(evs) != 1 {
		t.Fatalf("pod events = %d, want 1: %+v", len(evs), evs)
	}
	if evs[0].Reason != kube.HostAgentConflictReason || evs[0].Type != "Warning" || evs[0].Involved.Name != "gpuworks-agent-p0" {
		t.Fatalf("event = %+v, want Warning %s on gpuworks-agent-p0", evs[0], kube.HostAgentConflictReason)
	}
	if !strings.Contains(evs[0].Message, "gpuworks-agent uninstall") || strings.Contains(evs[0].Message, manualSecret) {
		t.Fatalf("event message = %q, want actionable guidance without secret", evs[0].Message)
	}

	// Removing gpuworks-agent.conf (what `gpuworks-agent uninstall` does) lets
	// the Kubernetes DaemonSet agent proceed cleanly on its next start.
	if err := os.Remove(agentconf.Path(state)); err != nil {
		t.Fatal(err)
	}
	conf, resolvedDir, explicitToken, err := resolveRunConfig(discardLog(), l, os.Getenv)
	if err != nil {
		t.Fatalf("resolveRunConfig after removing host config = %v", err)
	}
	if resolvedDir != state || explicitToken || conf.Token != "" {
		t.Fatalf("after cleanup: dir=%q explicitToken=%v token=%q, want %q/false/empty", resolvedDir, explicitToken, conf.Token, state)
	}
}

// TestKubeDaemonSetRefusesMalformedOrSlurmHostAgentConf verifies that even an
// unparseable or Slurm-configured gpuworks-agent.conf in the shared state
// directory triggers the clear host-agent conflict refusal before launch.resolve
// tries to read it.
func TestKubeDaemonSetRefusesMalformedOrSlurmHostAgentConf(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
	}{
		{"slurm config", "SERVER=https://gw.example:8800\nCONNECT_MODE=agent_dial\nSLURM_ENROLL_TOKEN=slurm-tok\nSLURM_NODE=gpu-1\n"},
		{"malformed config", "not a valid key value line\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k, _ := setupKubeConflictPod(t)
			state := t.TempDir()
			if err := os.WriteFile(agentconf.Path(state), []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			fs := flag.NewFlagSet("run", flag.ContinueOnError)
			l := newLaunchFlags(fs)
			_ = fs.Parse([]string{"--server", "https://gw.example:8800", "--state", state, "--driver", "kube"})
			_, _, _, err := resolveRunConfig(discardLog(), l, os.Getenv)
			if !errors.Is(err, errKubeHostAgentConfig) {
				t.Fatalf("resolveRunConfig (%s) = %v, want errKubeHostAgentConfig", tc.name, err)
			}
			if evs := k.Events("gpuworks-system"); len(evs) != 1 || evs[0].Reason != kube.HostAgentConflictReason {
				t.Fatalf("events (%s) = %+v, want one %s event", tc.name, evs, kube.HostAgentConflictReason)
			}
		})
	}
}

// TestKubeAcquireTokenDirectCallerAlsoRefusesHostAgentConf guards direct
// callers of kubeAcquireTokenOrStandBy even when conf.Token was pre-populated
// from a non-explicit source.
func TestKubeAcquireTokenDirectCallerAlsoRefusesHostAgentConf(t *testing.T) {
	setupKubeConflictPod(t)
	state := t.TempDir()
	if err := agentconf.Write(state, agentconf.Config{Server: "https://gw.example:8800", Token: "manual-tok"}); err != nil {
		t.Fatal(err)
	}
	conf := agentconf.Config{Server: "https://gw.example:8800", Token: "manual-tok", RuntimeDriver: kube.DriverName}
	var cfg agentapp.Config
	stoodBy, err := kubeAcquireTokenOrStandBy(discardLog(), &conf, &cfg, state, false)
	if !stoodBy || !errors.Is(err, errKubeHostAgentConfig) {
		t.Fatalf("kubeAcquireTokenOrStandBy = %v, %v; want stoodBy=true and errKubeHostAgentConfig", stoodBy, err)
	}
}

// TestKubePrepareRunLockConflictReportsActionableEvent verifies that when
// another agent (either a host agent or a previous DaemonSet pod still
// shutting down) holds agent.lock on the shared state directory,
// prepareKubeRun preserves errAgentAlreadyRunning, writes the termination log,
// and emits a neutral GpuworksStateDirLocked Warning event.
func TestKubePrepareRunLockConflictReportsActionableEvent(t *testing.T) {
	k, termLog := setupKubeConflictPod(t)
	state := t.TempDir()
	holder, err := acquireAgentLock(state)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()

	var mu sync.Mutex
	var reports []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/kube/conflict" {
			http.NotFound(w, r)
			return
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		reports = append(reports, body)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	err = prepareKubeRun(discardLog(), state, srv.URL, false)
	if !errors.Is(err, errAgentAlreadyRunning) {
		t.Fatalf("prepareKubeRun = %v, want errAgentAlreadyRunning", err)
	}
	mu.Lock()
	gotReports := append([]map[string]string(nil), reports...)
	mu.Unlock()
	if len(gotReports) != 1 || gotReports[0]["reason"] != kube.ConflictReasonStateDirLocked || gotReports[0]["node_name"] != "gpu-node-1" || gotReports[0]["token"] != "cluster-enroll-tok" {
		t.Fatalf("conflict reports = %+v, want one state_dir_locked report", gotReports)
	}
	if !strings.Contains(err.Error(), "gpuworks-agent uninstall") ||
		!strings.Contains(err.Error(), "delete the cluster entry and recreate it with a separate state directory") {
		t.Fatalf("error = %q, want uninstall and recreate remediation", err.Error())
	}
	gotTerm, readErr := os.ReadFile(termLog)
	if readErr != nil || !strings.Contains(string(gotTerm), "gpuworks-agent uninstall") {
		t.Fatalf("termination log = %q, %v", string(gotTerm), readErr)
	}
	evs := k.Events("gpuworks-system")
	if len(evs) != 1 || evs[0].Reason != kube.StateDirLockedReason {
		t.Fatalf("events = %+v, want one %s event", evs, kube.StateDirLockedReason)
	}
}

// TestKubeDaemonSetFailsClosedOnStatErrorAndInClusterClientFailure covers the
// two remaining error paths in checkKubeHostAgentConfig and
// reportKubeStartupWarning:
//  1. os.Stat returns a non-NotExist error (e.g. ENOTDIR when the state path
//     is a regular file): startup still fails closed, writes the termination
//     log, and records a Warning event on the pod.
//  2. kubeInClusterClient fails when reporting a host-agent conflict: startup
//     still returns errKubeHostAgentConfig and writes the termination log
//     without leaking the standalone token.
func TestKubeDaemonSetFailsClosedOnStatErrorAndInClusterClientFailure(t *testing.T) {
	t.Run("stat error fails closed with termination log and pod event", func(t *testing.T) {
		k, termLog := setupKubeConflictPod(t)
		notADir := filepath.Join(t.TempDir(), "state-as-file")
		if err := os.WriteFile(notADir, []byte("not a directory\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		fs := flag.NewFlagSet("run", flag.ContinueOnError)
		l := newLaunchFlags(fs)
		if err := fs.Parse([]string{"--server", "https://gw.example:8800", "--state", notADir, "--driver", "kube"}); err != nil {
			t.Fatal(err)
		}

		_, _, _, err := resolveRunConfig(discardLog(), l, os.Getenv)
		if err == nil || errors.Is(err, os.ErrNotExist) || errors.Is(err, errKubeHostAgentConfig) {
			t.Fatalf("resolveRunConfig = %v, want non-NotExist stat error", err)
		}
		gotTerm, readErr := os.ReadFile(termLog)
		if readErr != nil || !strings.Contains(string(gotTerm), agentconf.Path(notADir)) {
			t.Fatalf("termination log = %q, %v; want path %s", string(gotTerm), readErr, agentconf.Path(notADir))
		}
		evs := k.Events("gpuworks-system")
		if len(evs) != 1 || evs[0].Reason != kube.HostAgentConflictReason {
			t.Fatalf("events = %+v, want one %s event", evs, kube.HostAgentConflictReason)
		}
	})

	t.Run("in-cluster client failure still refuses startup and writes termination log", func(t *testing.T) {
		_, termLog := setupKubeConflictPod(t)
		kubeInClusterClient = func() (*kubeapi.Client, error) {
			return nil, errors.New("in-cluster client unavailable")
		}
		state := t.TempDir()
		const manualSecret = "manual-node-secret-still-hidden"
		if err := agentconf.Write(state, agentconf.Config{
			Server: "https://gw.example:8800",
			Token:  manualSecret,
		}); err != nil {
			t.Fatal(err)
		}

		fs := flag.NewFlagSet("run", flag.ContinueOnError)
		l := newLaunchFlags(fs)
		if err := fs.Parse([]string{"--server", "https://gw.example:8800", "--state", state, "--driver", "kube"}); err != nil {
			t.Fatal(err)
		}

		_, _, _, err := resolveRunConfig(discardLog(), l, os.Getenv)
		if !errors.Is(err, errKubeHostAgentConfig) {
			t.Fatalf("resolveRunConfig = %v, want errKubeHostAgentConfig", err)
		}
		gotTerm, readErr := os.ReadFile(termLog)
		if readErr != nil || !strings.Contains(string(gotTerm), agentconf.FileName) || strings.Contains(string(gotTerm), manualSecret) {
			t.Fatalf("termination log = %q, %v; want conflict explanation without secret", string(gotTerm), readErr)
		}
	})
}

// TestKubeExplicitTokenAndStandaloneHostAgentRemainSupported verifies that
// legitimate non-conflicting paths keep working unchanged:
// 1. Direct `--driver=kube --token=...` (and GPUWORKS_TOKEN) overrides.
// 2. Normal Kubernetes state directories containing only kube-node-token.json.
// 3. Standalone host agents reading gpuworks-agent.conf without --driver=kube.
func TestKubeExplicitTokenAndStandaloneHostAgentRemainSupported(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		envToken  string
		wantToken string
	}{
		{
			name:      "explicit --token overrides host conf and enroll token",
			args:      []string{"--server", "https://gw.example:8800", "--driver", "kube", "--token", "explicit-flag-tok"},
			wantToken: "explicit-flag-tok",
		},
		{
			name:      "explicit GPUWORKS_TOKEN overrides host conf and enroll token",
			args:      []string{"--server", "https://gw.example:8800", "--driver", "kube"},
			envToken:  "explicit-env-tok",
			wantToken: "explicit-env-tok",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupKubeConflictPod(t)
			state := t.TempDir()
			if err := agentconf.Write(state, agentconf.Config{
				Server: "https://gw.example:8800",
				Token:  "host-conf-tok-should-be-ignored",
			}); err != nil {
				t.Fatal(err)
			}
			if tc.envToken != "" {
				t.Setenv("GPUWORKS_TOKEN", tc.envToken)
			}
			t.Cleanup(func() {
				if heldAgentLock != nil {
					_ = heldAgentLock.Close()
					heldAgentLock = nil
				}
			})
			fs := flag.NewFlagSet("run", flag.ContinueOnError)
			l := newLaunchFlags(fs)
			if err := fs.Parse(append(append([]string(nil), tc.args...), "--state", state)); err != nil {
				t.Fatal(err)
			}
			conf, resolvedDir, explicitToken, err := resolveRunConfig(discardLog(), l, os.Getenv)
			if err != nil || !explicitToken || conf.Token != tc.wantToken || resolvedDir != state {
				t.Fatalf("resolveRunConfig = %+v %q %v %v; want token=%q explicit=true", conf, resolvedDir, explicitToken, err, tc.wantToken)
			}
			var cfg agentapp.Config
			stoodBy, err := kubeAcquireTokenOrStandBy(discardLog(), &conf, &cfg, state, explicitToken)
			if stoodBy || err != nil || conf.Token != tc.wantToken {
				t.Fatalf("kubeAcquireTokenOrStandBy = %v, %v, token=%q; want %q", stoodBy, err, conf.Token, tc.wantToken)
			}
		})
	}

	t.Run("state directory with only kube-node-token.json is allowed", func(t *testing.T) {
		setupKubeConflictPod(t)
		state := t.TempDir()
		raw, _ := json.Marshal(kube.Identity{NodeUUID: "n-1", NodeToken: "kube-tok", Entry: kube.EntryOf("cluster-enroll-tok")})
		if err := os.WriteFile(filepath.Join(state, kube.IdentityFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		fs := flag.NewFlagSet("run", flag.ContinueOnError)
		l := newLaunchFlags(fs)
		_ = fs.Parse([]string{"--server", "https://gw.example:8800", "--state", state, "--driver", "kube"})
		conf, _, explicitToken, err := resolveRunConfig(discardLog(), l, os.Getenv)
		if err != nil || explicitToken || conf.Token != "" {
			t.Fatalf("resolveRunConfig with kube-node-token.json = %+v %v %v", conf, explicitToken, err)
		}
	})

	t.Run("standalone host agent reads gpuworks-agent.conf normally", func(t *testing.T) {
		state := t.TempDir()
		if err := agentconf.Write(state, agentconf.Config{Server: "https://gw.example:8800", Token: "host-tok"}); err != nil {
			t.Fatal(err)
		}
		fs := flag.NewFlagSet("run", flag.ContinueOnError)
		l := newLaunchFlags(fs)
		_ = fs.Parse([]string{"--state", state})
		conf, _, explicitToken, err := resolveRunConfig(discardLog(), l, func(string) string { return "" })
		if err != nil || explicitToken || conf.Token != "host-tok" {
			t.Fatalf("standalone resolveRunConfig = %+v %v %v", conf, explicitToken, err)
		}
	})
}
