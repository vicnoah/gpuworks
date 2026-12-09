package credentialrotation

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// refusedRow is a launch on node refused for port, as the store keeps it.
func refusedRow(t *testing.T, uuid string, node uint, port int) store.Instance {
	t.Helper()
	raw, err := json.Marshal(proto.RuntimeFailure{Code: proto.ErrorEnginePortRefused, Port: port})
	if err != nil {
		t.Fatal(err)
	}
	return store.Instance{UUID: uuid, DeploymentID: 7, NodeID: node, State: proto.InstFailed, RuntimeFailure: string(raw)}
}

// TestResidencyPortRefusalByWhoHeldThePort holds the holder a refused port
// is put down to, one row of each kind.
//
//	go test ./internal/integrationtest/credentialrotation -count=1 -run '^TestResidency'
func TestResidencyPortRefusalByWhoHeldThePort(t *testing.T) {
	const port, self, stranger = 30001, 100, 200
	refused := refusedRow(t, "refused", 1, port)
	ours := func(pid int) bool { return pid == self }
	noListener := func(int) portListener { return portListener{} }
	listenerOf := func(pid int) func(int) portListener {
		return func(int) portListener {
			return portListener{line: "LISTEN 0 4096 *:30001 *:* users:((\"x\",pid=0,fd=3))", pids: []int{pid}}
		}
	}
	cases := []struct {
		name   string
		onNode []store.Instance
		listen func(int) portListener
		want   portHolder
	}{
		{"the server's own instance by its API port",
			[]store.Instance{{UUID: "owner", DeploymentID: 8, NodeID: 1, State: proto.InstRunning, APIPort: port}}, listenerOf(self), holderOwnInstance},
		{"the server's own instance by its other ports",
			[]store.Instance{{UUID: "owner", DeploymentID: 8, NodeID: 1, State: proto.InstRunning, APIPort: 30000, Ports: "[30000,30001]"}}, noListener, holderOwnInstance},
		{"an instance on another node is not on this node's port",
			[]store.Instance{{UUID: "elsewhere", DeploymentID: 8, NodeID: 2, State: proto.InstRunning, APIPort: port}}, listenerOf(self), holderHarness},
		{"the server's own failed row still holds its port",
			[]store.Instance{{UUID: "earlier", DeploymentID: 8, NodeID: 1, State: proto.InstFailed, APIPort: port}}, listenerOf(self), holderOwnInstance},
		{"the server's own instance pending removal still holds its port",
			[]store.Instance{{UUID: "leaving", DeploymentID: 8, NodeID: 1, State: proto.InstPendingRemoval, APIPort: port}}, listenerOf(self), holderOwnInstance},
		{"a stopped instance holds no port",
			[]store.Instance{{UUID: "stopped", DeploymentID: 8, NodeID: 1, State: proto.InstStopped, APIPort: port}}, noListener, holderUnknown},
		{"the server's own instance still starting",
			[]store.Instance{{UUID: "owner", DeploymentID: 8, NodeID: 1, State: proto.InstStarting, APIPort: port}}, listenerOf(self), holderOwnInstance},
		{"another logical node in this test process", nil, listenerOf(self), holderHarness},
		{"a process outside the platform", nil, listenerOf(stranger), holderOutside},
		{"a listener ss shows without a pid", nil, listenerOf(0), holderOutside},
		{"nobody", nil, noListener, holderUnknown},
		{"a listener probe that failed", nil, func(int) portListener { return portListener{probe: errors.New("ss: not found")} }, holderProbeFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := classifyRefusal(refused, port, append(c.onNode, refused), c.listen, ours)
			if r.holder != c.want {
				t.Fatalf("holder %d (%s), want %d", r.holder, r.seen, c.want)
			}
			for _, other := range c.onNode {
				if other.NodeID != 1 && !strings.Contains(r.seen, other.UUID+" on node 2") {
					t.Fatalf("the record %q does not name %s, given the same port on node 2", r.seen, other.UUID)
				}
			}
		})
	}
}

// TestResidencyPortRefusalVerdict holds what refusals make of a C13 subtest
// that passed its own checks: the server's own instance or this test
// process holding the port fails it, a process outside or nobody found makes
// it NO-DATA, never a pass, and no refusal leaves it a pass.
func TestResidencyPortRefusalVerdict(t *testing.T) {
	if noData, err := refusalVerdict(nil); err != nil || len(noData) != 0 {
		t.Fatalf("no refusal: %v %v, want a pass", noData, err)
	}
	others := []portRefusal{{uuid: "b", holder: holderOutside}, {uuid: "c", holder: holderUnknown}}
	noData, err := refusalVerdict(others)
	if err != nil || len(noData) != 2 {
		t.Fatalf("outside and unknown: %v %v, want two NO-DATA records", noData, err)
	}
	for i, prefix := range []string{"environment: ", "holder unknown: "} {
		if !strings.HasPrefix(noData[i], prefix) {
			t.Errorf("record %d = %q, want it to start %q", i, noData[i], prefix)
		}
	}
	for _, failing := range []portRefusal{{uuid: "d", holder: holderOwnInstance}, {uuid: "a", holder: holderHarness}, {uuid: "e", holder: holderProbeFailed}} {
		if noData, err := refusalVerdict(append(others, failing)); err == nil || noData != nil {
			t.Fatalf("with holder %d: %v %v, want a failure and no NO-DATA", failing.holder, noData, err)
		}
	}
}

// TestResidencyOnlyAPortRefusalIsLeftOut holds that C13 leaves out only a
// failed row with no container refused for its port; every other row counts.
func TestResidencyOnlyAPortRefusalIsLeftOut(t *testing.T) {
	refused := refusedRow(t, "refused", 1, 30001)
	if port, ok := refusedPort(refused); !ok || port != 30001 {
		t.Fatalf("a refused launch: %d %v, want port 30001", port, ok)
	}
	withContainer := refused
	withContainer.ContainerID = "ctr"
	inUse := refused
	raw, _ := json.Marshal(proto.RuntimeFailure{Code: proto.ErrorEnginePortInUse, Port: 30001})
	inUse.RuntimeFailure = string(raw)
	running := store.Instance{UUID: "running", State: proto.InstRunning, APIPort: 30001}
	for name, inst := range map[string]store.Instance{"a row with a container": withContainer, "another failure": inUse, "a running row": running} {
		if _, ok := refusedPort(inst); ok {
			t.Errorf("%s is left out of the pair's instances", name)
		}
	}
}

// TestResidencyOurProcessIsThisTestAndItsChildren holds the harness check:
// this test process and a process it started are ours, init is not.
func TestResidencyOurProcessIsThisTestAndItsChildren(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc, which only Linux has")
	}
	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	if !ourProcess(os.Getpid()) || !ourProcess(child.Process.Pid) {
		t.Fatalf("this process (%d) and its child (%d) are not ours", os.Getpid(), child.Process.Pid)
	}
	if ourProcess(1) {
		t.Fatal("init is ours")
	}
}

// TestResidencyListenerProbeThatSawNothingIsNotAFreePort holds the probe
// apart from the holder: a port nobody listens on, in an output that lists
// other listeners, is "nobody found"; an output with no listener at all is a
// probe that failed (this test process itself listens), and so is ss
// failing, and either fails the row instead of making it NO-DATA.
func TestResidencyListenerProbeThatSawNothingIsNotAFreePort(t *testing.T) {
	out := "LISTEN 0      4096       127.0.0.1:41234 0.0.0.0:* users:((\"credentialrotat\",pid=77,fd=9))\n" +
		"LISTEN 0      4096            [::]:30001    [::]:* users:((\"fake-engine\",pid=78,fd=3))\n" +
		"LISTEN 0      4096         0.0.0.0:30001 0.0.0.0:*\n"
	l := listenerIn(out, 30001)
	if l.probe != nil || !slices.Equal(l.pids, []int{78}) || !strings.Contains(l.line, "[::]:30001") || !strings.Contains(l.line, "0.0.0.0:30001") {
		t.Fatalf("a held port: %+v, want both lines and pid 78", l)
	}
	if l := listenerIn(out, 30002); l.probe != nil || l.line != "" {
		t.Fatalf("a free port beside other listeners: %+v, want nobody and no probe failure", l)
	}
	refused := refusedRow(t, "refused", 1, 30002)
	if r := classifyRefusal(refused, 30002, []store.Instance{refused}, func(p int) portListener { return listenerIn(out, p) }, func(int) bool { return false }); r.holder != holderUnknown {
		t.Fatalf("a free port beside other listeners: holder %d (%s), want unknown", r.holder, r.seen)
	}
	for name, empty := range map[string]string{"empty": "", "blank": " \n\n"} {
		l := listenerIn(empty, 30001)
		if l.probe == nil {
			t.Fatalf("%s output: %+v, want a probe failure", name, l)
		}
		r := classifyRefusal(refused, 30001, []store.Instance{refused}, func(int) portListener { return l }, func(int) bool { return false })
		if r.holder != holderProbeFailed {
			t.Fatalf("%s output: holder %d (%s), want a failed probe", name, r.holder, r.seen)
		}
		if noData, err := refusalVerdict([]portRefusal{r}); err == nil || noData != nil {
			t.Fatalf("%s output: %v %v, want a failure and no NO-DATA", name, noData, err)
		}
	}
}

// TestResidencyAnyListenerOfOursOnThePortIsOurs holds every pid on the port
// to the harness check: a process outside the test on 0.0.0.0:P and one of
// ours on [::]:P make the holder ours, and the row fails.
func TestResidencyAnyListenerOfOursOnThePortIsOurs(t *testing.T) {
	const self, stranger = 100, 200
	out := "LISTEN 0      4096         0.0.0.0:30001 0.0.0.0:* users:((\"other\",pid=200,fd=3))\n" +
		"LISTEN 0      4096            [::]:30001    [::]:* users:((\"fake-engine\",pid=100,fd=7))\n"
	l := listenerIn(out, 30001)
	if !slices.Equal(l.pids, []int{stranger, self}) {
		t.Fatalf("pids %v, want the outside one and ours", l.pids)
	}
	refused := refusedRow(t, "refused", 1, 30001)
	r := classifyRefusal(refused, 30001, []store.Instance{refused}, func(int) portListener { return l }, func(pid int) bool { return pid == self })
	if r.holder != holderHarness {
		t.Fatalf("an outside listener beside one of ours: holder %d (%s), want ours", r.holder, r.seen)
	}
	if noData, err := refusalVerdict([]portRefusal{r}); err == nil || noData != nil {
		t.Fatalf("an outside listener beside one of ours: %v %v, want a failure", noData, err)
	}
}
