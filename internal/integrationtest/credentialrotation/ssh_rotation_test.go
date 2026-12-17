package credentialrotation

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentapp "gpuworks.ai/gpuworks/internal/agent/app"
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/provision"
	"gpuworks.ai/gpuworks/internal/server/recovery"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// countingProxy forwards TCP to an agent's server_dial listener and counts
// the connections the server opens through it, so a test can tell a session
// that stayed from one dialled again. drop closes every connection open
// now, as a network that loses them does.
type countingProxy struct {
	listener net.Listener
	target   string
	accepted atomic.Int64
	mu       sync.Mutex
	open     map[net.Conn]struct{}
}

func newCountingProxy(t *testing.T, target string) *countingProxy {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &countingProxy{listener: l, target: target, open: map[net.Conn]struct{}{}}
	go p.serve()
	t.Cleanup(func() { _ = l.Close(); p.drop() })
	return p
}

func (p *countingProxy) addr() string { return p.listener.Addr().String() }

func (p *countingProxy) serve() {
	for {
		in, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.accepted.Add(1)
		out, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = in.Close()
			continue
		}
		p.mu.Lock()
		p.open[in], p.open[out] = struct{}{}, struct{}{}
		p.mu.Unlock()
		go p.pipe(in, out)
		go p.pipe(out, in)
	}
}

func (p *countingProxy) pipe(dst, src net.Conn) {
	_, _ = io.Copy(dst, src)
	_ = dst.Close()
	_ = src.Close()
	p.mu.Lock()
	delete(p.open, dst)
	delete(p.open, src)
	p.mu.Unlock()
}

func (p *countingProxy) drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c := range p.open {
		_ = c.Close()
	}
}

// sshNodeSide is one node reached over SSH: its sshd, the agent behind it
// and whether that agent runs.
type sshNodeSide struct {
	sshd    *recordingSSHD
	running atomic.Bool
}

// rowSSHKey is M4: the platform SSH key rotation. Before it, the ssh node
// is recovered over SSH with the key of then, and a server_dial node is
// dialled. After it, the server logs in with the new key only: a host that
// authorized only the old key refuses it (the operator's authorize step is
// needed, ADR 0035), and once the new key is authorized, the probe and an
// SSH recovery of the ssh node use it. The server_dial node's session, made
// before the rotation, stays the same session throughout; when its
// connection is lost, the operator's recovery logs in with the new key,
// finds the agent running and has the server dial it again, which
// authenticates with the node's token, not with any SSH key.
func (w *world) rowSSHKey() row {
	var oldFingerprint, oldPublicKey string
	ssh := &sshNodeSide{sshd: w.sshd}
	dial := &sshNodeSide{sshd: newRecordingSSHD(w.t)}
	var dialUUID, dialToken string
	var proxy *countingProxy
	// dialled is how many connections the server made to the server_dial
	// node before the rotation: the one session it is to keep.
	var dialled int64
	sshUUID := w.node(sshNode).UUID

	setCredential := func(t *testing.T, uuid string, side *sshNodeSide) provision.ProbeResult {
		var out struct {
			AuthMode string                 `json:"auth_mode"`
			Probe    *provision.ProbeResult `json:"probe"`
		}
		decode(t, w.call(t, w.admin, http.MethodPut, "/api/v1/nodes/"+uuid+"/ssh", map[string]any{"host": "127.0.0.1", "port": side.sshd.port, "user": side.sshd.user,
			"auth_mode": provision.AuthPlatformKey, "probe": true}, http.StatusOK), &out)
		if out.AuthMode != provision.AuthPlatformKey || out.Probe == nil {
			t.Fatalf("node SSH credential = %+v", out)
		}
		return *out.Probe
	}
	recover := func(t *testing.T, uuid string) recovery.Outcome {
		var out recovery.Outcome
		decode(t, w.call(t, w.admin, http.MethodPost, "/api/v1/nodes/"+uuid+"/recovery/probe", nil, http.StatusOK), &out)
		return out
	}
	// onlyKey holds that since mark the sshd was offered and accepted only
	// fingerprint, at least once.
	onlyKey := func(t *testing.T, side *sshNodeSide, mark sshdSnapshot, fingerprint string) []string {
		offered, accepted, commands := side.sshd.since(mark)
		if len(accepted) == 0 || slices.ContainsFunc(offered, func(f string) bool { return f != fingerprint }) || slices.ContainsFunc(accepted, func(f string) bool { return f != fingerprint }) {
			t.Fatalf("the server offered %v and logged in with %v, want only %s", offered, accepted, fingerprint)
		}
		return commands
	}
	// stopSSHNode stops the ssh node's agent, as a host whose agent died.
	stopSSHNode := func(t *testing.T) {
		ssh.running.Store(false)
		w.env.StopNode(t, sshNode)
		w.waitOffline(t, sshUUID)
	}
	// recoverSSHNode has the operator's recovery restart the stopped ssh
	// node's agent over SSH with fingerprint.
	recoverSSHNode := func(t *testing.T, fingerprint string) {
		mark := ssh.sshd.mark()
		out := recover(t, sshUUID)
		if !out.Recovered || out.Action != "restart" || !out.Probe.Reachable || !out.Probe.AgentInstalled {
			t.Fatalf("SSH recovery of the ssh node = %+v", out)
		}
		commands := onlyKey(t, ssh, mark, fingerprint)
		if !slices.Contains(commands, "systemctl restart gpuworks-agent") {
			t.Fatalf("SSH recovery ran %q", commands)
		}
		w.env.WaitNodeOnline(t, sshNode)
	}

	return row{cell: "M4",
		before: func(t *testing.T) {
			var key struct {
				Fingerprint string `json:"fingerprint"`
				PublicKey   string `json:"public_key"`
			}
			decode(t, w.call(t, w.admin, http.MethodGet, "/api/v1/ssh-key", nil, http.StatusOK), &key)
			oldFingerprint, oldPublicKey = key.Fingerprint, key.PublicKey
			if oldFingerprint == "" || oldPublicKey == "" {
				t.Fatalf("platform key = %+v", key)
			}

			// The ssh node: its host authorized the platform key of now.
			ssh.running.Store(true)
			ssh.sshd.setHost(sshHost{
				running:   ssh.running.Load,
				unitToken: func() string { return w.node(sshNode).Token },
				server:    w.env.URL(),
				restart: func() {
					ssh.running.Store(true)
					w.env.StartNode(w.t, sshNode)
				},
			})
			ssh.sshd.authorize(t, oldPublicKey)
			mark := ssh.sshd.mark()
			if probe := setCredential(t, sshUUID, ssh); !probe.Reachable || !probe.AgentRunning {
				t.Fatalf("probe of the ssh node = %+v", probe)
			}
			onlyKey(t, ssh, mark, oldFingerprint)
			stopSSHNode(t)
			recoverSSHNode(t, oldFingerprint)

			// The server_dial node: an agent listening behind the counting
			// proxy, dialled by the server with its token.
			listen := "127.0.0.1:" + strconv.Itoa(freePort(t))
			// The proxy outlives this step: the after step drops it.
			proxy = newCountingProxy(w.t, listen)
			var created struct {
				Node struct {
					UUID string `json:"uuid"`
				} `json:"node"`
				Token string `json:"token"`
			}
			decode(t, w.call(t, w.admin, http.MethodPost, "/api/v1/nodes", map[string]any{"name": "dial", "connect_mode": "server_dial", "host_address": proxy.addr()}, http.StatusCreated), &created)
			dialUUID, dialToken = created.Node.UUID, created.Token
			if dialUUID == "" || dialToken == "" {
				t.Fatalf("server_dial node = %+v", created)
			}
			w.startServerDialAgent(t, dialToken, listen)
			dial.running.Store(true)
			dial.sshd.setHost(sshHost{
				running:   dial.running.Load,
				unitToken: func() string { return dialToken },
				restart:   func() { w.t.Error("the server_dial node's agent runs; recovery must not restart it") },
			})
			dial.sshd.authorize(t, oldPublicKey)
			if err := w.env.DialServerAgent(context.Background(), proxy.addr(), dialToken); err != nil {
				t.Fatalf("dial the server_dial node: %v", err)
			}
			w.waitOnline(t, dialUUID)
			mark = dial.sshd.mark()
			if probe := setCredential(t, dialUUID, dial); !probe.Reachable || !probe.AgentRunning {
				t.Fatalf("probe of the server_dial node = %+v", probe)
			}
			onlyKey(t, dial, mark, oldFingerprint)
			// The server dials both lanes: the control lane and the data
			// lane. The count is taken once the data lane is attached: until
			// then the server is still dialling it, and an attempt that
			// reaches the agent before it has read the session it belongs to
			// is refused (stale_session) and dialled again 200 ms later.
			if !w.env.EventuallyNoFail(30*time.Second, func() bool {
				return w.env.Hub().DataLaneState(dialUUID) == "attached" && proxy.accepted.Load() >= 2
			}) {
				t.Fatalf("the server dialled the two-lane server_dial node %d times, data lane %s", proxy.accepted.Load(), w.env.Hub().DataLaneState(dialUUID))
			}
			dialled = proxy.accepted.Load()
		},
		after: func(t *testing.T, r rotation) {
			if r.oldFingerprint != oldFingerprint {
				t.Fatalf("the rotation replaced %s, the hosts trust %s", r.oldFingerprint, oldFingerprint)
			}
			// The server_dial session from before the rotation is the one
			// still serving: the rotation dialled nothing.
			if n, lane := proxy.accepted.Load(), w.env.Hub().DataLaneState(dialUUID); n != dialled || !w.env.Hub().Online(dialUUID) || lane != "attached" {
				t.Fatalf("after the rotation the server_dial node was dialled %d times (%d before), online %v, data lane %s", n, dialled, w.env.Hub().Online(dialUUID), lane)
			}

			// A host that authorized only the old key refuses the server now:
			// the server offers the new key only.
			mark := ssh.sshd.mark()
			if probe := setCredential(t, sshUUID, ssh); probe.Reachable {
				t.Fatalf("a host that trusts only the old key let the server in: %+v", probe)
			}
			if offered, accepted, _ := ssh.sshd.since(mark); len(offered) == 0 || len(accepted) != 0 || slices.Contains(offered, oldFingerprint) {
				t.Fatalf("after the rotation the server offered %v, logged in with %v", offered, accepted)
			}

			// Its agent stops, and the SSH recovery is refused too: no login,
			// nothing run on the host, the node stays offline.
			stopSSHNode(t)
			mark = ssh.sshd.mark()
			if out := recover(t, sshUUID); out.Recovered || out.Probe.Reachable || out.ErrorCode == "" {
				t.Fatalf("SSH recovery through a host that trusts only the old key = %+v", out)
			}
			if offered, accepted, commands := ssh.sshd.since(mark); len(offered) == 0 || len(accepted) != 0 || len(commands) != 0 || slices.Contains(offered, oldFingerprint) {
				t.Fatalf("the refused recovery offered %v, logged in with %v, ran %q", offered, accepted, commands)
			}
			if w.env.Hub().Online(sshUUID) {
				t.Fatal("the ssh node came back through a host that trusts only the old key")
			}

			// The console gives the operator the command that authorizes the
			// new key (ADR 0035), and the operator runs it on both hosts.
			var key struct {
				Fingerprint      string `json:"fingerprint"`
				AuthorizeCommand string `json:"authorize_command"`
			}
			decode(t, w.call(t, w.admin, http.MethodGet, "/api/v1/ssh-key", nil, http.StatusOK), &key)
			newKey := strings.TrimSpace(r.newPublicKey)
			if key.Fingerprint != r.newFingerprint || !strings.Contains(key.AuthorizeCommand, newKey) || strings.Contains(key.AuthorizeCommand, strings.TrimSpace(oldPublicKey)) {
				t.Fatalf("the console's key after the rotation = %+v, want the command for %s", key, r.newFingerprint)
			}
			ssh.sshd.authorize(t, newKey)
			dial.sshd.authorize(t, newKey)
			mark = ssh.sshd.mark()
			if probe := setCredential(t, sshUUID, ssh); !probe.Reachable || !probe.AgentInstalled || probe.AgentRunning {
				t.Fatalf("probe of the stopped ssh node with the new key = %+v", probe)
			}
			onlyKey(t, ssh, mark, r.newFingerprint)
			recoverSSHNode(t, r.newFingerprint)

			if n := proxy.accepted.Load(); n != dialled || !w.env.Hub().Online(dialUUID) {
				t.Fatalf("the server_dial node was dialled %d times, %d before, online %v", n, dialled, w.env.Hub().Online(dialUUID))
			}

			// The server_dial node loses its connection; the operator's
			// recovery logs in with the new key, finds the agent running and
			// has the server dial it again.
			proxy.drop()
			w.waitOffline(t, dialUUID)
			mark = dial.sshd.mark()
			out := recover(t, dialUUID)
			if !out.Recovered || out.Action != "reconnect" || !out.Probe.AgentRunning {
				t.Fatalf("recovery of the server_dial node = %+v", out)
			}
			onlyKey(t, dial, mark, r.newFingerprint)
			// Both lanes again.
			if !w.env.EventuallyNoFail(30*time.Second, func() bool { return proxy.accepted.Load() >= dialled+2 }) || !w.env.Hub().Online(dialUUID) {
				t.Fatalf("the server_dial node was not dialled again on both lanes: %d connections, %d before", proxy.accepted.Load(), dialled)
			}
		},
	}
}

func (w *world) waitOnline(t testing.TB, uuid string) {
	t.Helper()
	if !w.env.EventuallyNoFail(30*time.Second, func() bool { return w.env.Hub().Online(uuid) }) {
		t.Fatalf("node %s did not come online", uuid)
	}
}

func (w *world) waitOffline(t testing.TB, uuid string) {
	t.Helper()
	// Recovery reads both the session table and the node's row.
	if !w.env.EventuallyNoFail(30*time.Second, func() bool {
		row, err := w.env.Store().NodeByUUID(uuid)
		return !w.env.Hub().Online(uuid) && err == nil && row.State == store.NodeStateOffline
	}) {
		t.Fatalf("node %s did not go offline", uuid)
	}
}

// startServerDialAgent runs a real agent in server_dial mode listening on
// listen, as an installed server_dial host does.
func (w *world) startServerDialAgent(t *testing.T, token, listen string) {
	t.Helper()
	driver := testenv.NewFakeDriver("docker")
	ctx, cancel := context.WithCancel(context.Background())
	ag := agentapp.New(agentapp.Config{
		Token: token, StateDir: w.t.TempDir(), Driver: driver, ForceDriver: "docker", ConnectMode: "server_dial", ListenAddr: listen,
		NodeLogs: agentapp.NoNodeLogs,
		// Two lanes, as the agent's command line defaults to: the server
		// dials the data lane too.
		DataLane: true,
		Prober:   testenv.NewFakeProber([]proto.GPUInfo{{Index: 0, UUID: "GPU-dial-0", Name: "A100", Vendor: "nvidia", PCIeBDF: "0000:02:00.0", MemoryTotalBytes: 80 << 30, Healthy: true}}),
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	done := make(chan struct{})
	go func() { defer close(done); _ = ag.Run(ctx) }()
	w.t.Cleanup(func() { cancel(); <-done; driver.CloseAll() })
	// The listener is up when it accepts.
	if !w.env.EventuallyNoFail(10*time.Second, func() bool {
		c, err := net.Dial("tcp", listen)
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	}) {
		t.Fatalf("the server_dial agent does not listen on %s", listen)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
