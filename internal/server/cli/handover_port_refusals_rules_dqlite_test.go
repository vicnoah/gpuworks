//go:build linux && dqlite && hamatrix

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

//	go test -tags=dqlite,nosqlite3,hamatrix ./internal/server/cli -count=1 -run '^TestHandoverPortRefusal'

// refusedRow is a retained launch of deployment 7 on node n1 refused for
// port 30003, in the shape GET /api/v1/instances answers.
func refusedRow() handoverInstance {
	failure, _ := json.Marshal(map[string]any{"code": "ENGINE_PORT_REFUSED", "params": map[string]any{"phase": "container_prepare", "port": 30003},
		"message": "ENGINE_PORT_REFUSED: port 30003 is already in use on this node; nothing was started"})
	return handoverInstance{UUID: "refused0000000000000000000000000", DeploymentID: 7, NodeUUID: "n1", State: "failed", APIPort: 30003, Ports: []int{30003}, RuntimeFailure: failure}
}

func runningRow(uuid string, deployment uint, node string, port int) handoverInstance {
	return handoverInstance{UUID: uuid, DeploymentID: deployment, NodeUUID: node, State: "running", ContainerID: "c-" + uuid, APIPort: port, Ports: []int{port}}
}

// containersOf is the agents' containers of the running rows.
func containersOf(rows ...handoverInstance) map[string]int {
	out := map[string]int{}
	for _, r := range rows {
		if r.State == "running" {
			out[r.UUID[:12]]++
		}
	}
	return out
}

func noListener(int) portListener { return portListener{} }

// The four holders of a retained refused row, each with the deployment's
// replacement running: the server's own instance on that node and port, or
// this test process inside the agent's own range, fails the fleet; a
// process outside the platform or nobody found leaves the row out and
// makes the round NO-DATA, never a pass.
func TestHandoverPortRefusalByWhoHeldThePort(t *testing.T) {
	replacement := runningRow("replacement00000000000000000000a", 7, "n1", 30011)
	for _, tc := range []struct {
		name     string
		holder   []handoverInstance
		listen   func(int) portListener
		want     refusalHolder
		problem  bool
		noData   string
		notCount bool
	}{
		{name: "the server's own instance", holder: []handoverInstance{runningRow("holder000000000000000000000000ab", 3, "n1", 30003)}, listen: noListener,
			want: holderOwnInstance, problem: true},
		{name: "a process outside the platform", listen: func(port int) portListener {
			if port == 30003 {
				return portListener{line: "LISTEN 0 4096 0.0.0.0:30003 0.0.0.0:* users:((\"other\",pid=42,fd=3))"}
			}
			return portListener{}
		}, want: holderOutside, noData: "environment"},
		{name: "another logical node of this harness", listen: func(port int) portListener {
			if port == 30003 {
				return portListener{line: "LISTEN 0 4096 0.0.0.0:30003 0.0.0.0:* users:((\"fake-engine\",pid=43,fd=3))", ours: true}
			}
			return portListener{}
		}, want: holderHarness, problem: true},
		{name: "nobody found", listen: noListener, want: holderUnknown, noData: "holder unknown"},
		{name: "a listener probe that failed", listen: func(int) portListener { return portListener{probe: errors.New("ss: not found")} },
			want: holderProbeFailed, problem: true},
		// The same port on another node is that node's own: not a holder.
		{name: "an instance on another node", holder: []handoverInstance{runningRow("elsewhere0000000000000000000000ab", 3, "n2", 30003)}, listen: noListener,
			want: holderUnknown, noData: "holder unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &handoverCluster{}
			rows := append([]handoverInstance{refusedRow(), replacement}, tc.holder...)
			want := map[uint]int{7: 1}
			for _, h := range tc.holder {
				want[h.DeploymentID] = 1
			}
			f := c.fleetOf(want, rows, containersOf(rows...), tc.listen)
			r := c.refusals.seen[refusedRow().UUID]
			if r.holder != tc.want {
				t.Fatalf("holder = %d (%s), want %d", r.holder, r.seen, tc.want)
			}
			if got := f.uuids(7); len(got) != 1 || got[0] != replacement.UUID {
				t.Fatalf("deployment 7 counts %v, want only the replacement", got)
			}
			ownProblem := false
			for _, p := range f.problems {
				if strings.Contains(p, "handed out a port it already uses") || strings.Contains(p, "this test process holds a port in the agent's own engine range") || strings.Contains(p, "who held the port cannot be told") {
					ownProblem = true
				} else {
					t.Fatalf("unexpected problem: %s", p)
				}
			}
			if ownProblem != tc.problem {
				t.Fatalf("problems %v, want the refused-port problem %v", f.problems, tc.problem)
			}
			err := r.outcome()
			var none noData
			switch {
			case tc.noData == "" && err != nil:
				t.Fatalf("outcome %v, want none (the fleet fails instead)", err)
			case tc.noData != "" && (!errors.As(err, &none) || !strings.Contains(err.Error(), tc.noData)):
				t.Fatalf("outcome %v, want NO-DATA %s", err, tc.noData)
			}
		})
	}
}

// A refused row whose deployment runs no replacement yet still counts: the
// fleet is not what was asked for.
func TestHandoverPortRefusalWithoutAReplacementCounts(t *testing.T) {
	c := &handoverCluster{}
	rows := []handoverInstance{refusedRow()}
	f := c.fleetOf(map[uint]int{7: 1}, rows, containersOf(rows...), noListener)
	if len(f.problems) == 0 || len(f.uuids(7)) != 1 {
		t.Fatalf("a refused row with no replacement left the fleet settled: %v", f.problems)
	}
}

// Any other failed row counts as before, a failed row with a container
// among them.
func TestHandoverPortRefusalLeavesOtherFailuresCounted(t *testing.T) {
	other := refusedRow()
	other.RuntimeFailure = json.RawMessage(`{"code":"ENGINE_EXITED","params":{"phase":"serving"}}`)
	withContainer := refusedRow()
	withContainer.UUID = "withcontainer000000000000000000a"
	withContainer.ContainerID = "c-1"
	replacement := runningRow("replacement00000000000000000000a", 7, "n1", 30011)
	for _, failed := range []handoverInstance{other, withContainer} {
		c := &handoverCluster{}
		rows := []handoverInstance{failed, replacement}
		f := c.fleetOf(map[uint]int{7: 1}, rows, containersOf(rows...), noListener)
		if len(f.uuids(7)) != 2 || len(f.problems) == 0 {
			t.Fatalf("failed row %s was left out: %v, problems %v", failed.UUID, f.uuids(7), f.problems)
		}
		if len(c.refusals.seen) != 0 {
			t.Fatalf("failed row %s was taken for a port refusal", failed.UUID)
		}
	}
}

// outsideHolder is a listener of a process outside the platform on every
// port.
func outsideHolder(int) portListener {
	return portListener{line: "LISTEN 0 4096 0.0.0.0:30003 0.0.0.0:* users:((\"other\",pid=42,fd=3))"}
}

// A refusal first seen in the event's settle phase, before any row's check
// began, makes every row and probe of the event NO-DATA, through the same
// verdict their subtests log: each of their fleet counts may have passed
// only because the row was left out.
func TestHandoverPortRefusalInTheSettlePhaseMarksEveryRow(t *testing.T) {
	c := &handoverCluster{}
	eventStart := time.Now()
	rows := []handoverInstance{refusedRow(), runningRow("replacement00000000000000000000a", 7, "n1", 30011)}
	c.fleetOf(map[uint]int{7: 1}, rows, containersOf(rows...), outsideHolder)
	time.Sleep(time.Millisecond)
	checksBegan := time.Now()
	if got := c.refusals.since(checksBegan); len(got) != 0 {
		t.Fatalf("refusals since the checks began = %v; the per-row window this replaces would miss it", got)
	}
	for _, row := range []string{"C4", "C5", "O4", "P1"} {
		line, fail := rowVerdict(row, c.outcomeSince(nil, eventStart))
		if fail != nil || !strings.HasPrefix(line, "NO-DATA "+row+" environment: ") {
			t.Fatalf("%s: line %q, failure %v, want a NO-DATA line for the row", row, line, fail)
		}
	}
	// The next event starts after it: the refusal is not charged again.
	if line, fail := rowVerdict("C4", c.outcomeSince(nil, time.Now())); line != "" || fail != nil {
		t.Fatalf("the next event: line %q, failure %v, want a pass", line, fail)
	}
}

// What a row's check returned, judged with the event's refusals, decides
// its subtest: a real failure stands; the server's own port or one this
// test process holds fails every row; a check's own NO-DATA and a refusal
// make one NO-DATA line; no refusal leaves the check's outcome as it was.
func TestHandoverPortRefusalOutcomeIsTheRowsVerdict(t *testing.T) {
	outside := portRefusal{uuid: "u1", deployment: 7, node: "n1", port: 30003, holder: holderOutside, seen: "a process outside the platform: x"}
	own := portRefusal{uuid: "u2", deployment: 7, node: "n1", port: 30004, holder: holderOwnInstance, seen: "instance h of deployment 3"}
	harness := portRefusal{uuid: "u3", deployment: 7, node: "n1", port: 30005, holder: holderHarness, seen: "this test process or one it started (harness): x"}
	failure := errors.New("the fleet is not what was asked for")
	for _, tc := range []struct {
		name      string
		check     error
		refusals  []portRefusal
		wantLine  string
		wantFails bool
	}{
		{name: "a pass and no refusal", wantLine: ""},
		{name: "a real failure with a refusal", check: failure, refusals: []portRefusal{outside}, wantFails: true},
		{name: "a failure joined with a NO-DATA", check: errors.Join(noData{errors.New("bare 503")}, failure), refusals: []portRefusal{outside}, wantFails: true},
		{name: "the server's own port", refusals: []portRefusal{outside, own}, wantFails: true},
		{name: "a port this test process holds", refusals: []portRefusal{outside, harness}, wantFails: true},
		{name: "a listener probe that failed", refusals: []portRefusal{outside, {uuid: "u4", holder: holderProbeFailed}}, wantFails: true},
		{name: "a pass and a refusal", refusals: []portRefusal{outside}, wantLine: "NO-DATA C4 environment: "},
		{name: "a NO-DATA and a refusal", check: noData{errors.New("bare 503 in 2s")}, refusals: []portRefusal{outside}, wantLine: "NO-DATA C4 bare 503 in 2s; environment: "},
		{name: "a NO-DATA and no refusal", check: noData{errors.New("bare 503 in 2s")}, wantLine: "NO-DATA C4 bare 503 in 2s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line, fail := rowVerdict("C4", eventOutcome(tc.check, tc.refusals))
			if (fail != nil) != tc.wantFails {
				t.Fatalf("failure %v, want failing %v", fail, tc.wantFails)
			}
			if !strings.HasPrefix(line, tc.wantLine) || (tc.wantLine == "") != (line == "") || strings.Contains(line, "\n") {
				t.Fatalf("line %q, want one line starting %q", line, tc.wantLine)
			}
		})
	}
}

// The harness check: this test process and a process it started are ours,
// init is not.
func TestHandoverPortRefusalOurProcessIsThisTestAndItsChildren(t *testing.T) {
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

// An instance of the same node holds the port in any state but stopped, as
// the allocator counts them: a port given to one still starting, to an
// earlier failed row or to one pending removal is the server's own;
// instances on other nodes given the same number are named in the record
// and do not decide the holder.
func TestHandoverPortRefusalHolderStates(t *testing.T) {
	starting := runningRow("starting00000000000000000000000a", 3, "n1", 30003)
	starting.State, starting.ContainerID = "starting", ""
	for _, state := range []string{"failed", "pending-removal"} {
		held := runningRow("held0000000000000000000000000000", 3, "n1", 30003)
		held.State, held.ContainerID = state, ""
		if r := classifyRefusal(refusedRow(), 30003, []handoverInstance{refusedRow(), held}, noListener); r.holder != holderOwnInstance {
			t.Fatalf("a %s instance on the port: holder %d (%s), want the server's own", state, r.holder, r.seen)
		}
	}
	stopped := runningRow("stopped000000000000000000000000a", 3, "n1", 30003)
	stopped.State = "stopped"
	elsewhere := runningRow("elsewhere0000000000000000000000a", 4, "n2", 30003)
	harness := func(int) portListener { return portListener{line: "LISTEN 0 4096 0.0.0.0:30003", ours: true} }
	if r := classifyRefusal(refusedRow(), 30003, []handoverInstance{refusedRow(), starting}, noListener); r.holder != holderOwnInstance {
		t.Fatalf("an instance still starting on the port: holder %d (%s), want the server's own", r.holder, r.seen)
	}
	if r := classifyRefusal(refusedRow(), 30003, []handoverInstance{refusedRow(), stopped}, noListener); r.holder != holderUnknown {
		t.Fatalf("a stopped instance on the port: holder %d (%s), want unknown", r.holder, r.seen)
	}
	r := classifyRefusal(refusedRow(), 30003, []handoverInstance{refusedRow(), elsewhere}, harness)
	if r.holder != holderHarness || !strings.Contains(r.seen, elsewhere.UUID+" on node n2") {
		t.Fatalf("another node given the same port: holder %d, record %q, want the harness and that instance named", r.holder, r.seen)
	}
}

// The listener probe is held apart from the holder: a port nobody listens
// on, in an output that lists other listeners, is "nobody found"; an output
// with no listener at all is a probe that failed (this test process itself
// listens), and so is ss failing, and either fails the round instead of
// making it NO-DATA.
func TestHandoverPortRefusalListenerProbeThatSawNothingIsNotAFreePort(t *testing.T) {
	out := "LISTEN 0      4096       127.0.0.1:41234 0.0.0.0:* users:((\"cli.test\",pid=77,fd=9))\n" +
		"LISTEN 0      4096            [::]:30003    [::]:* users:((\"fake-engine\",pid=78,fd=3))\n" +
		"LISTEN 0      4096         0.0.0.0:30003 0.0.0.0:*\n"
	l, pids := listenerIn(out, 30003)
	if l.probe != nil || !slices.Equal(pids, []int{78}) || !strings.Contains(l.line, "[::]:30003") || !strings.Contains(l.line, "0.0.0.0:30003") {
		t.Fatalf("a held port: %+v pids %v, want both lines and pid 78", l, pids)
	}
	if l, _ := listenerIn(out, 30004); l.probe != nil || l.line != "" {
		t.Fatalf("a free port beside other listeners: %+v, want nobody and no probe failure", l)
	}
	free := func(p int) portListener { l, _ := listenerIn(out, p); return l }
	if r := classifyRefusal(refusedRow(), 30004, []handoverInstance{refusedRow()}, free); r.holder != holderUnknown || r.fails() {
		t.Fatalf("a free port beside other listeners: holder %d (%s), want unknown", r.holder, r.seen)
	}
	for name, empty := range map[string]string{"empty": "", "blank": " \n\n"} {
		l, _ := listenerIn(empty, 30003)
		if l.probe == nil {
			t.Fatalf("%s output: %+v, want a probe failure", name, l)
		}
		r := classifyRefusal(refusedRow(), 30003, []handoverInstance{refusedRow()}, func(int) portListener { return l })
		if r.holder != holderProbeFailed || !r.fails() || r.outcome() != nil {
			t.Fatalf("%s output: holder %d (%s), outcome %v, want a failed probe that fails the round", name, r.holder, r.seen, r.outcome())
		}
		if line, fail := rowVerdict("C4", eventOutcome(nil, []portRefusal{r})); fail == nil || line != "" {
			t.Fatalf("%s output: line %q, failure %v, want the row to fail", name, line, fail)
		}
	}
}

// A process outside the test on 0.0.0.0:P and one of ours on [::]:P: every
// pid on the port is read, and one of ours makes the holder ours, so the
// round fails instead of being put down to the environment.
func TestHandoverPortRefusalAnyListenerOfOursOnThePortIsOurs(t *testing.T) {
	out := "LISTEN 0      4096         0.0.0.0:30003 0.0.0.0:* users:((\"other\",pid=1,fd=3))\n" +
		"LISTEN 0      4096            [::]:30003    [::]:* users:((\"fake-engine\",pid=" + strconv.Itoa(os.Getpid()) + ",fd=7))\n"
	if _, pids := listenerIn(out, 30003); !slices.Equal(pids, []int{1, os.Getpid()}) {
		t.Fatalf("pids %v, want the outside one and ours", pids)
	}
	l := listenerOn(out, 30003, ourProcess)
	r := classifyRefusal(refusedRow(), 30003, []handoverInstance{refusedRow()}, func(int) portListener { return l })
	if r.holder != holderHarness || !r.fails() {
		t.Fatalf("an outside listener beside one of ours: holder %d (%s), want ours, failing", r.holder, r.seen)
	}
}

// A probe has no NO-DATA of its own: a probe check that returns NO-DATA
// fails its subtest, and only a refusal seen in its event makes it NO-DATA.
func TestHandoverPortRefusalAProbesOwnNoDataFails(t *testing.T) {
	own := noData{errors.New("bare 503 in 2s")}
	if line, fail := rowVerdict("P1", probeOutcome(own, nil)); fail == nil || line != "" {
		t.Fatalf("a probe's own NO-DATA: line %q, failure %v, want a failure", line, fail)
	}
	outside := portRefusal{uuid: "u1", deployment: 7, node: "n1", port: 30003, holder: holderOutside, seen: "a process outside the platform: x"}
	if line, fail := rowVerdict("P1", probeOutcome(own, []portRefusal{outside})); fail == nil || line != "" {
		t.Fatalf("a probe's own NO-DATA beside a refusal: line %q, failure %v, want a failure", line, fail)
	}
	if line, fail := rowVerdict("P1", probeOutcome(nil, []portRefusal{outside})); fail != nil || !strings.HasPrefix(line, "NO-DATA P1 environment: ") {
		t.Fatalf("a passing probe beside a refusal: line %q, failure %v, want NO-DATA from the refusal", line, fail)
	}
	if line, fail := rowVerdict("P1", probeOutcome(nil, nil)); fail != nil || line != "" {
		t.Fatalf("a passing probe: line %q, failure %v, want a pass", line, fail)
	}
}
