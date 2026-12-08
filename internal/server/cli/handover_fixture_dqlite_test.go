//go:build linux && dqlite && hamatrix

package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	agentapp "gpuworks.ai/gpuworks/internal/agent/app"
	"gpuworks.ai/gpuworks/internal/agent/gpu"
	"gpuworks.ai/gpuworks/internal/agent/runtime/recording"
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// handoverCluster is three `gpuworks serve` members (newThreeMemberServeCluster)
// with agents in the test process that reach them through one entry, as
// agents reach a cluster through its VIP or load balancer.
type handoverCluster struct {
	// root is the test the cluster belongs to: a member started again
	// during a subtest must outlive that subtest.
	root    *testing.T
	members []*clusterServeMember
	entry   *handoverEntry
	token   string
	agents  []*handoverAgent
	// hub is the model repository downloads come from, behind a slow site
	// rule set up once.
	hubOnce sync.Once
	hub     *testenv.ModelHub
	// hubModel is the model registered for the hub's repository, once:
	// a repository is one model, and every event downloads it again.
	hubModel uint
	// engine is the fake engine binary the agents' runtimes start.
	engine string
}

// handoverEntry forwards each TCP connection to the first member in order
// that accepts one: an entry in front of the members. A member that stops or
// is frozen refuses or does not answer, and the agent's next dial reaches
// another member.
type handoverEntry struct {
	listener net.Listener
	order    atomic.Pointer[[]string]
	mu       sync.Mutex
	conns    map[net.Conn]string
}

func newHandoverEntry(t *testing.T, addresses []string) *handoverEntry {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e := &handoverEntry{listener: listener, conns: map[net.Conn]string{}}
	e.prefer(addresses)
	go e.serve()
	t.Cleanup(func() {
		_ = listener.Close()
		e.mu.Lock()
		for c := range e.conns {
			_ = c.Close()
		}
		e.mu.Unlock()
	})
	return e
}

func (e *handoverEntry) url() string { return "http://" + e.listener.Addr().String() }

// prefer sets the order in which the entry tries the members.
func (e *handoverEntry) prefer(addresses []string) {
	order := append([]string(nil), addresses...)
	e.order.Store(&order)
}

func (e *handoverEntry) serve() {
	for {
		client, err := e.listener.Accept()
		if err != nil {
			return
		}
		go e.forward(client)
	}
}

func (e *handoverEntry) forward(client net.Conn) {
	var upstream net.Conn
	var target string
	for _, address := range *e.order.Load() {
		conn, err := net.DialTimeout("tcp", address, time.Second)
		if err == nil {
			upstream, target = conn, address
			break
		}
	}
	if upstream == nil {
		_ = client.Close()
		return
	}
	e.mu.Lock()
	e.conns[client], e.conns[upstream] = target, target
	e.mu.Unlock()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(upstream, client); done <- struct{}{} }()
	go func() { _, _ = io.Copy(client, upstream); done <- struct{}{} }()
	<-done
	_ = client.Close()
	_ = upstream.Close()
	e.mu.Lock()
	delete(e.conns, client)
	delete(e.conns, upstream)
	e.mu.Unlock()
}

// cut closes every connection the entry forwards to address, as a member
// whose process is gone ends them; a frozen process keeps its sockets open.
func (e *handoverEntry) cut(address string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for c, target := range e.conns {
		if target == address {
			_ = c.Close()
		}
	}
}

// handoverAgent is one node: the agent's own code with the recording runtime
// and the fake engine, so instances pass their health checks and the
// containers the agent runs are counted.
type handoverAgent struct {
	name, uuid string
	driver     *recording.Driver
	stateDir   string
}

// buildEngine builds the fake engine (test/fake-engine) into dir.
func buildEngine(dir string) (string, error) {
	bin := filepath.Join(dir, "fake-engine")
	root, err := repositoryRoot()
	if err != nil {
		return "", err
	}
	build := exec.Command("go", "build", "-o", bin, "./test/fake-engine")
	build.Dir = root
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build the fake engine: %v\n%s", err, out)
	}
	return bin, nil
}

func repositoryRoot() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("no caller")
	}
	return filepath.Abs(filepath.Join(filepath.Dir(file), "..", "..", ".."))
}

// addAgent creates a node through the API and runs its agent until the test
// ends. ports is the engine port range the node reports; two nodes on one
// test machine need ranges of their own.
func (c *handoverCluster) addAgent(t *testing.T, name string, cards int, ports proto.PortRange) *handoverAgent {
	t.Helper()
	if c.engine == "" {
		engine, err := buildEngine(c.root.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		c.engine = engine
	}
	engine := c.engine
	var created struct {
		Node struct {
			UUID string `json:"uuid"`
		} `json:"node"`
		Token string `json:"token"`
	}
	c.api(t, http.MethodPost, "/api/v1/nodes", map[string]any{"name": name, "server_url": c.entry.url()}, http.StatusCreated, &created)
	gpus := make([]proto.GPUInfo, cards)
	for i := range gpus {
		gpus[i] = proto.GPUInfo{Index: i, UUID: fmt.Sprintf("GPU-%s-%d", name, i), Name: "A100", MemoryTotalBytes: 80 << 30, Vendor: "nvidia", ComputeCapability: "8.0", Healthy: true}
	}
	state := filepath.Join(t.TempDir(), name)
	driver := recording.New(filepath.Join(state, "runtime.json")).WithEngine(engine)
	// The agent logs to a file in its state directory, which the test
	// keeps with the members' logs when it fails.
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	agentLog, err := os.Create(filepath.Join(state, "agent.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agentLog.Close() })
	a := &handoverAgent{name: name, uuid: created.Node.UUID, driver: driver, stateDir: state}
	ag := agentapp.New(agentapp.Config{
		ServerURL: c.entry.url(), Token: created.Token, StateDir: state, Driver: driver, ForceDriver: "docker",
		Prober: &gpu.FixedProber{GPUs: gpus, VendorName: "nvidia"}, DataLane: true, EnginePorts: &ports,
		NetworkInterfaceResolver: func(string) (string, error) { return "fake0", nil },
		NetworkInventory: func() proto.NetInventory {
			return proto.NetInventory{Interfaces: []proto.NetInterface{{Name: "fake0", State: "up", Addrs: []string{"127.0.0.1/8"}}},
				Management: &proto.ManagementAddress{Interface: "fake0", IP: "127.0.0.1"}}
		},
		HostSystemUUID: func() string { return "handover-" + name },
	}, slog.New(slog.NewTextHandler(agentLog, nil)))
	// The fake engines of the containers still running when the test ends
	// are stopped after the agent (cleanups run last registered first), so
	// none outlives the test holding a port of the node's released range.
	t.Cleanup(func() {
		for _, id := range a.running() {
			_ = driver.Stop(context.Background(), id)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = ag.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	c.agents = append(c.agents, a)
	c.eventually(t, name+" online with its cards", 2*time.Minute, func() bool {
		var node struct {
			State    string `json:"state"`
			GPUCount int    `json:"gpu_count"`
		}
		return c.try(http.MethodGet, "/api/v1/nodes/"+a.uuid, nil, http.StatusOK, &node) == nil && node.State == "online" && node.GPUCount == cards
	})
	return a
}

// running is the containers the agent's runtime runs now.
func (a *handoverAgent) running() []string {
	ids, _ := a.driver.RunningContainers(context.Background())
	return ids
}

// live is the members whose server process runs and is not frozen.
func (c *handoverCluster) live() []*clusterServeMember {
	var out []*clusterServeMember
	for _, m := range c.members {
		if m.running() && !m.frozen.Load() {
			out = append(out, m)
		}
	}
	return out
}

// try sends one API request through the first live member that answers
// with want; any member forwards business to the leader.
// The error, when no member does, holds every member's.
func (c *handoverCluster) try(method, path string, body any, want int, out any) error {
	var errs []error
	for _, m := range c.live() {
		err := c.tryOn(m, method, path, body, want, out)
		if err == nil {
			return nil
		}
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		return errors.New("no member is live")
	}
	return errors.Join(errs...)
}

// handoverStatusError is a member's answer with a status other than the one
// asked for.
type handoverStatusError struct {
	method, path, member string
	code                 int
	body                 []byte
}

func (e *handoverStatusError) Error() string {
	return fmt.Sprintf("%s %s through %s: %d %s", e.method, e.path, e.member, e.code, e.body)
}

// onlyAnswered reports whether every member that answered err's request
// answered code, and at least one did; members that did not answer at all
// are not counted.
func onlyAnswered(err error, code int) bool {
	var answers []*handoverStatusError
	var walk func(error)
	walk = func(err error) {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range joined.Unwrap() {
				walk(e)
			}
			return
		}
		var status *handoverStatusError
		if errors.As(err, &status) {
			answers = append(answers, status)
		}
	}
	walk(err)
	for _, a := range answers {
		if a.code != code {
			return false
		}
	}
	return len(answers) > 0
}

// retryUnavailable is try repeated while the members that answer all
// answer 503, for up to bound: right after a leadership change a member
// answers 503 while its business generation starts, and the operator tries
// again. Any other answer ends it.
func (c *handoverCluster) retryUnavailable(method, path string, body any, want int, out any, bound time.Duration) error {
	for deadline := time.Now().Add(bound); ; time.Sleep(2 * time.Second) {
		err := c.try(method, path, body, want, out)
		if err == nil || !onlyAnswered(err, http.StatusServiceUnavailable) || time.Now().After(deadline) {
			return err
		}
	}
}

// tryOn sends one API request to member m; want 0 takes any 2xx.
func (c *handoverCluster) tryOn(m *clusterServeMember, method, path string, body any, want int, out any) error {
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	req, err := http.NewRequest(method, "http://"+m.http+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := handoverHTTP.Do(req)
	if err != nil {
		return err
	}
	data, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if want == 0 && (resp.StatusCode < 200 || resp.StatusCode > 299) || want != 0 && resp.StatusCode != want {
		return &handoverStatusError{method: method, path: path, member: m.name, code: resp.StatusCode, body: bytes.TrimSpace(data)}
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%s %s: %w: %s", method, path, err, data)
		}
	}
	return nil
}

var handoverHTTP = &http.Client{Timeout: 30 * time.Second}

// api is try repeated until it answers want, for up to a minute: it sets up
// a scenario's state, not the work a cell judges, and around a leader change
// a member can refuse until it observes the new leader.
func (c *handoverCluster) api(t *testing.T, method, path string, body any, want int, out any) {
	t.Helper()
	var err error
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if err = c.try(method, path, body, want, out); err == nil {
			return
		}
	}
	t.Fatal(err)
}

func (c *handoverCluster) eventually(t *testing.T, what string, bound time.Duration, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(bound); !ok(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			c.dumpTerms(t)
			t.Fatalf("%s did not happen within %s", what, bound)
		}
	}
}

// running reports that the member's server process has not exited.
func (m *clusterServeMember) running() bool {
	if m.server == nil {
		return false
	}
	select {
	case err := <-m.exited:
		m.exited <- err
		return false
	default:
		return true
	}
}

// helperPID is the pid of the member's database process: the child of its
// server named gpuworks-dqlite.
func (m *clusterServeMember) helperPID(t *testing.T) int {
	t.Helper()
	pid := childNamed(m.server.Process.Pid, "gpuworks-dqlite")
	if pid == 0 {
		t.Fatalf("%s has no database process", m.name)
	}
	return pid
}

// childNamed is the first child of parent whose command is name, or 0.
func childNamed(parent int, name string) int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...: comm may hold spaces, so read after the
		// last parenthesis.
		text := string(stat)
		end := strings.LastIndexByte(text, ')')
		begin := strings.IndexByte(text, '(')
		if begin < 0 || end < begin || text[begin+1:end] != name {
			continue
		}
		fields := strings.Fields(text[end+1:])
		if len(fields) < 2 {
			continue
		}
		if ppid, _ := strconv.Atoi(fields[1]); ppid == parent {
			return pid
		}
	}
	return 0
}

// termRecord is one line of a member's log about its leadership term.
type termRecord struct {
	at    time.Time
	start bool
}

var (
	logTime = regexp.MustCompile(`^time=(\S+)`)
	// termStop is the end of a term: the role lost, or the term ended
	// with its business generation (withdrawn, or the process stopping).
	termStop  = regexp.MustCompile(`msg="stopping controller (after local scheduling role lost|with its business generation)"`)
	termDrain = regexp.MustCompile(`msg="leader-only workers still stopping after the drain limit`)
)

// terms is every term start and stop m's logs record, the logs of its
// earlier runs included, in order.
func (m *clusterServeMember) terms() []termRecord {
	var out []termRecord
	for _, path := range m.logs() {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 1<<20), 1<<20)
		for scanner.Scan() {
			line := scanner.Text()
			start := termStarted.MatchString(line)
			if !start && !termStop.MatchString(line) {
				continue
			}
			match := logTime.FindStringSubmatch(line)
			if match == nil {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, match[1])
			if err != nil {
				continue
			}
			out = append(out, termRecord{at: at, start: start})
		}
		_ = f.Close()
	}
	slices.SortStableFunc(out, func(a, b termRecord) int { return a.at.Compare(b.at) })
	return out
}

// logs is the member's log file and its rotated predecessors, oldest first.
func (m *clusterServeMember) logs() []string {
	rotated, _ := filepath.Glob(m.log + ".*")
	var out []string
	for _, p := range rotated {
		if !strings.HasSuffix(p, ".out") {
			out = append(out, p)
		}
	}
	return append(out, m.log)
}

func (c *handoverCluster) dumpTerms(t *testing.T) {
	t.Helper()
	for _, m := range c.members {
		id, leads := memberLeads(m)
		var lines []string
		for _, r := range m.terms() {
			lines = append(lines, fmt.Sprintf("%s %s", r.at.Format("15:04:05.000"), map[bool]string{true: "start", false: "stop"}[r.start]))
		}
		t.Logf("%s (running %t, frozen %t) names leader %d, leads %t; terms: %s", m.name, m.running(), m.frozen.Load(), id, leads, strings.Join(lines, ", "))
	}
}

// freeze stops a process with SIGSTOP; thaw continues it.
func freeze(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
}

func thaw(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, syscall.SIGCONT); err != nil && !errors.Is(err, syscall.ESRCH) {
		t.Fatal(err)
	}
}
