//go:build linux && dqlite && hamatrix

package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/enrollment"
	"gpuworks.ai/gpuworks/internal/testenv"
)

// handoverEvent is one way a member stops leading. apply makes it happen to
// leader and brings every member back, as the hosts' service managers and
// operators do; moves says the leadership must end up on another member.
// without names in-flight rows (inflightWork) this event does not start, or
// handoverDrain for the drain-limit check it does not make: a known defect
// fails them under this event, and they are not claimed here.
type handoverEvent struct {
	name    string
	moves   bool
	without []string
	apply   func(t *testing.T, c *handoverCluster, leader *clusterServeMember)
}

// handoverEvents are the ways leadership ends that three serve processes on
// one host can reproduce. A normal stop of the leader (SIGTERM) waits on an
// election here; a stopping leader that hands over first is GWKS-765.
var handoverEvents = []handoverEvent{
	{name: "E4t planned lead transfer", moves: true, apply: func(t *testing.T, c *handoverCluster, leader *clusterServeMember) {
		target := c.followersOf(leader)[0]
		response, err := app.ClusterUpgradeStep(background(), target.cfg(), enrollment.ClusterUpgradeLead, time.Minute)
		if err != nil || response.Refused != "" || response.Error != "" {
			t.Fatalf("lead on %s: %v (refused %q, error %q)", target.name, err, response.Refused, response.Error)
		}
		// The step returns when the database leadership has moved; the old
		// leader's process learns it from its next observation, so wait for
		// another member to lead before judging the handover.
		c.eventually(t, "another member leading", time.Minute, func() bool {
			for _, m := range c.followersOf(leader) {
				if _, leads := m.leadsNow(); leads {
					return true
				}
			}
			return false
		})
	}},
	{name: "E4 unplanned election, database process frozen", moves: true, apply: func(t *testing.T, c *handoverCluster, leader *clusterServeMember) {
		// The leader's database process stops answering until another
		// member has taken over, as a storage stall or a lost scheduler slice
		// long enough for an election does.
		pid := leader.helperPID(t)
		freeze(t, pid)
		defer thaw(t, pid)
		c.eventually(t, "another member leading", time.Minute, func() bool {
			for _, m := range c.followersOf(leader) {
				if _, leads := m.leadsNow(); leads {
					return true
				}
			}
			return false
		})
	}},
	{name: "E15 server process frozen for 2 s", apply: func(t *testing.T, c *handoverCluster, leader *clusterServeMember) {
		leader.frozen.Store(true)
		freeze(t, leader.server.Process.Pid)
		time.Sleep(2 * time.Second)
		thaw(t, leader.server.Process.Pid)
		leader.frozen.Store(false)
	}},
	{name: "E3 leader killed, agents on a follower", moves: true, apply: func(t *testing.T, c *handoverCluster, leader *clusterServeMember) {
		c.pinAgents(t, c.followersOf(leader)[0])
		c.kill(t, leader)
		c.leadership(t, c.followersOf(leader), 2*time.Minute)
		c.restart(t, leader)
	}},
	{name: "E3r leader killed, agents on the leader", moves: true, apply: func(t *testing.T, c *handoverCluster, leader *clusterServeMember) {
		c.pinAgents(t, leader)
		c.kill(t, leader)
		c.leadership(t, c.followersOf(leader), 2*time.Minute)
		c.restart(t, leader)
	}},
	// Without C8: the image copy the dead process drove stays syncing
	// (GWKS-778).
	{name: "E14 database process killed", moves: true, without: []string{"C8"}, apply: func(t *testing.T, c *handoverCluster, leader *clusterServeMember) {
		// The server exits when its database process does (E8's exit 75
		// takes the same path: cluster.helperDied), and is started again.
		c.helperKill(t, leader)
		c.leadership(t, c.followersOf(leader), 2*time.Minute)
		c.restart(t, leader)
	}},
	// Without C8: as E14 (GWKS-778). Without the drain check: a staggered
	// start can leave the first leader without majority contact, and its
	// lost term's workers outlive the drain limit (GWKS-784).
	{name: "E9s all stopped, staggered start", without: []string{"C8", handoverDrain}, apply: func(t *testing.T, c *handoverCluster, leader *clusterServeMember) {
		for _, m := range c.members {
			c.kill(t, m)
		}
		// One member back alone has no majority and runs no term.
		c.launch(leader)
		time.Sleep(20 * time.Second)
		if leader.termNow() {
			t.Fatalf("%s runs a term alone", leader.name)
		}
		c.launch(c.followersOf(leader)[0])
		time.Sleep(40 * time.Second)
		c.launch(c.followersOf(leader)[1])
		for _, m := range c.members {
			m.awaitStatus(t, "/healthz", http.StatusOK, 3*time.Minute)
		}
	}},
	{name: "E10m upgrade with a migration window", moves: false, apply: func(t *testing.T, c *handoverCluster, leader *clusterServeMember) {
		// The followers, then the leader, are replaced by a build with one
		// migration more; the leader's replacement is a plain stop, since
		// `lead` is refused to a member whose program is ahead of the
		// schema. Business closes from the second replacement until the
		// window finishes.
		newer := []string{handoverNewerBuildEnv + "=1"}
		for _, m := range append(c.followersOf(leader), leader) {
			stopped(t, m)
			m.env = newer
			c.restart(t, m)
		}
		for _, action := range []string{enrollment.ClusterUpgradeBegin, enrollment.ClusterUpgradeMigrate, enrollment.ClusterUpgradeFinish} {
			c.upgradeStep(t, action)
		}
	}},
}

// handoverDrain is the drain-limit check's name in an event's without.
const handoverDrain = "drain"

// upgradeStep runs one step of a cluster upgrade on the database leader,
// asking every member until the leader takes it; a step refused because a
// member has not reported its new migration list yet is asked again.
func (c *handoverCluster) upgradeStep(t *testing.T, action string) {
	t.Helper()
	var last string
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
		for _, m := range c.members {
			response, err := app.ClusterUpgradeStep(background(), m.cfg(), action, time.Minute)
			if err != nil {
				last = fmt.Sprintf("%s on %s: %v", action, m.name, err)
				continue
			}
			if !response.Leader {
				continue
			}
			if response.Refused != "" || response.Error != "" {
				last = fmt.Sprintf("%s on %s: refused %q, error %q (phase %s)", action, m.name, response.Refused, response.Error, response.Phase)
				continue
			}
			t.Logf("%s on %s: phase %s, applied %d+%d of %d+%d", action, m.name, response.Phase, response.Applied, response.AppliedExtensions, response.Known, response.KnownExtensions)
			return
		}
	}
	t.Fatalf("the upgrade step %s did not run within 3 minutes: %s", action, last)
}

// Every way a member stops leading moves the leader-only control loops to
// exactly one member and they carry on there without doing anything twice.
// Three `gpuworks serve` members with their real database processes run two
// nodes whose agents (the agent's own code, the recording runtime and the
// fake engine) reach the cluster through one entry, as through a VIP. For
// each event the test:
//
//   - asks for a second replica of the watched deployment just before the
//     event, so the placement is in flight while the leadership changes;
//   - waits until one member names itself leader with its leadership term
//     running and no other member runs one (the term runs every leader-only
//     worker, businessWorkerPlan; TestALeaderChangeMovesEveryLeaderOnlyWorker
//     proves a term is all of them) and, when the event moves the
//     leadership, that the old leader's surviving process ended its term;
//   - requires the deployment to end with exactly the two replicas, the
//     first one kept, every one running, and the agents running exactly
//     their containers: no duplicate replica, no orphan container;
//   - requires no member's term to have outlived the drain limit;
//   - starts a model download and an image copy between the nodes just
//     before the event, and requires the download to land and the copy to
//     land or end failed in a way one operator retry completes, one more
//     allowed for each further leader change (inflightWork, retryAllowed);
//   - then checks each row's work under the new leader (rowProbes).
//
// Events and rows a known defect fails are not here: a lone leader without a
// majority (two members down, a rolling restart) leaves a lost term's
// workers past the drain limit (GWKS-784), so those events are left out; a
// peer model copy can be left syncing by any end of a term (GWKS-779), so
// that row is left out; and an event's without names the in-flight rows or
// the drain check a defect fails under it. Each comes back with its fix.
// Every cell this test runs must pass.
//
// Rows whose work this harness cannot drive (PD, multi-node, storage, Agent
// upgrades, cloud providers, usage report) are not claimed here; a server
// benchmark has its own test (TestAServerBenchmarkDoesNotOutliveTheMemberThatDroveIt).
//
// The matrix takes 10 to 20 minutes, so it has a tag of its own and the
// clustered engine suite (make test-dqlite-engine) does not run it.
//
//	GPUWORKS_DQLITE_BIN=<helper> GPUWORKS_TEST_STRICT=1 go test -tags=dqlite,nosqlite3,hamatrix ./internal/server/cli -count=1 -timeout 90m -run '^TestEveryControllerHandsOverOnEveryWayLeadershipEnds$'
func TestEveryControllerHandsOverOnEveryWayLeadershipEnds(t *testing.T) {
	// Each event's left-out rows must be rows of inflightWork or the drain
	// check, checked before the cluster is built.
	rows := append(inflightRows(&handoverCluster{}), handoverDrain)
	for _, ev := range handoverEvents {
		for _, row := range ev.without {
			if !slices.Contains(rows, row) {
				t.Fatalf("%s leaves out %s, which is no in-flight row", ev.name, row)
			}
		}
	}
	c := newHandoverCluster(t)
	model := c.handoverModel(t)
	watched, err := c.deploy(t, model, "handover-watched")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.settled(t, map[uint]int{watched: 1}, 3*time.Minute); err != nil {
		t.Fatal(err)
	}
	probes := c.rowProbes(model, watched)
	for _, ev := range handoverEvents {
		if !t.Run(ev.name, func(t *testing.T) { c.handover(t, ev, watched, probes) }) {
			// A failed event can leave the cluster where the next one
			// proves nothing: bring it back before going on.
			c.recover(t, watched)
		}
	}
}

// handover runs one event and checks what it must leave behind.
func (c *handoverCluster) handover(t *testing.T, ev handoverEvent, watched uint, probes []probe) {
	leader := c.leadership(t, nil, 3*time.Minute)
	before, err := c.settled(t, map[uint]int{watched: 1}, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s leads; the watched deployment runs %v", leader.name, before.uuids(watched))
	since := time.Now()
	drained := map[*clusterServeMember]int{}
	for _, m := range c.members {
		drained[m] = m.recordedSince(termDrain, since)
	}
	if err := c.try(http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d/replicas", watched), map[string]any{"replicas": 2}, 0, nil); err != nil {
		t.Fatalf("scale to 2: %v", err)
	}
	checks := map[string]func(*testing.T) error{}
	for _, w := range c.inflightWork() {
		if !slices.Contains(ev.without, w.row) {
			checks[w.row] = w.begin(t)
		}
	}
	ev.apply(t, c, leader)
	next := c.leadership(t, nil, 3*time.Minute)
	t.Logf("%s leads after the event", next.name)
	if ev.moves && next == leader {
		c.dumpTerms(t)
		t.Fatalf("%s still leads after %s", leader.name, ev.name)
	}
	if next != leader && leader.running() && !leader.began.After(since) && leader.recordedSince(termStop, since) == 0 {
		c.dumpTerms(t)
		t.Fatalf("%s lost the leadership to %s and its log records no end of its term", leader.name, next.name)
	}
	c.agentsOnline(t, 3*time.Minute)
	grown, err := c.settled(t, map[uint]int{watched: 2}, 3*time.Minute)
	if err != nil {
		c.dumpTerms(t)
		t.Fatalf("the replica asked for before the event: %v", err)
	}
	for _, kept := range before.uuids(watched) {
		if !slices.Contains(grown.uuids(watched), kept) {
			t.Fatalf("the replica that ran before the event (%s) was replaced: %v", kept, grown.uuids(watched))
		}
	}
	if created, err := c.createdSince(watched, since); err != nil || created != 1 {
		c.dumpTerms(t)
		t.Fatalf("the deployment's timeline records %d instances created for the one replica asked for (%v)", created, err)
	}
	if err := c.try(http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d/replicas", watched), map[string]any{"replicas": 1}, 0, nil); err != nil {
		t.Fatalf("scale back to 1: %v", err)
	}
	if _, err := c.settled(t, map[uint]int{watched: 1}, 3*time.Minute); err != nil {
		t.Fatalf("scaled back to 1: %v", err)
	}
	for _, w := range c.inflightWork() {
		check := checks[w.row]
		if check == nil {
			continue
		}
		t.Run(w.row, func(t *testing.T) {
			if err := check(t); err != nil {
				c.dumpTerms(t)
				t.Fatal(err)
			}
		})
	}
	for _, p := range probes {
		t.Run(p.row, func(t *testing.T) {
			if err := p.check(t, since); err != nil {
				c.dumpTerms(t)
				t.Fatal(err)
			}
		})
	}
	for _, m := range c.members {
		n := m.recordedSince(termDrain, since)
		switch {
		case n <= drained[m]:
		case slices.Contains(ev.without, handoverDrain):
			// Not judged here; logged so the defect stays visible.
			t.Logf("%s: a lost term outlived the drain limit %d times (left out of this event)", m.name, n-drained[m])
		default:
			t.Errorf("%s: a lost term outlived the drain limit %d times", m.name, n-drained[m])
		}
	}
	if final := c.leadership(t, nil, time.Minute); final != next {
		t.Logf("the leadership moved again during the checks: %s -> %s", next.name, final.name)
	}
}

// recover brings every member back and the watched deployment to one
// replica after a failed event.
func (c *handoverCluster) recover(t *testing.T, watched uint) {
	t.Helper()
	for _, m := range c.members {
		if m.frozen.Load() {
			thaw(t, m.server.Process.Pid)
			m.frozen.Store(false)
		}
		if m.server != nil && m.running() {
			if pid := childNamed(m.server.Process.Pid, "gpuworks-dqlite"); pid != 0 {
				_ = syscall.Kill(pid, syscall.SIGCONT)
			}
			continue
		}
		c.restart(t, m)
	}
	c.leadership(t, nil, 3*time.Minute)
	_ = c.try(http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d/replicas", watched), map[string]any{"replicas": 1}, 0, nil)
	if _, err := c.settled(t, map[uint]int{watched: 1}, 3*time.Minute); err != nil {
		t.Logf("after recovering: %v", err)
	}
}

// newHandoverCluster is three serve members, an entry in front of them, and
// two nodes of two cards each.
func newHandoverCluster(t *testing.T) *handoverCluster {
	t.Helper()
	members := newThreeMemberServeCluster(t)
	c := &handoverCluster{root: t, members: members}
	var addresses []string
	for _, m := range members {
		addresses = append(addresses, m.http)
	}
	c.entry = newHandoverEntry(t, addresses)
	t.Cleanup(func() { c.keepLogsOnFailure(t) })
	c.token = c.login(t)
	c.addAgent(t, "handover-a", 2, engineRange(t))
	c.addAgent(t, "handover-b", 2, engineRange(t))
	return c
}

// login signs in on whichever member answers: a cluster that was ready may
// refuse business for a moment while it settles its first leadership.
func (c *handoverCluster) login(t *testing.T) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": "admin", "password": majorityTestPassword})
	var token, last string
	c.eventually(t, "a login", 2*time.Minute, func() bool {
		for _, m := range c.members {
			response, err := http.Post("http://"+m.http+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
			if err != nil {
				last = err.Error()
				continue
			}
			var login struct {
				Token string `json:"token"`
			}
			err = json.NewDecoder(response.Body).Decode(&login)
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK && err == nil && login.Token != "" {
				token = login.Token
				return true
			}
			last = fmt.Sprintf("%s: %d", m.name, response.StatusCode)
		}
		return false
	})
	if token == "" {
		t.Fatalf("no login: %s", last)
	}
	return token
}

// keepLogsOnFailure copies the members' server logs and the agents' logs out
// of the test's temporary directory when the test failed, which is removed
// after it.
func (c *handoverCluster) keepLogsOnFailure(t *testing.T) {
	if !t.Failed() {
		return
	}
	kept, err := os.MkdirTemp("", "gpuworks-handover-logs-")
	if err != nil {
		t.Logf("the members' logs are not kept: %v", err)
		return
	}
	for _, m := range c.members {
		for _, path := range m.logs() {
			data, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			_ = os.WriteFile(filepath.Join(kept, m.name+"-"+filepath.Base(path)), data, 0o600)
		}
	}
	for _, a := range c.agents {
		if data, err := os.ReadFile(filepath.Join(a.stateDir, "agent.log")); err == nil {
			_ = os.WriteFile(filepath.Join(kept, a.name+"-agent.log"), data, 0o600)
		}
	}
	t.Logf("the members' and agents' logs are kept in %s", kept)
}

// engineRange is an engine port range of a node's own: the server hands each
// node's engines ports from that node's range, and two nodes on one test
// host need ranges of their own. testenv.ReserveEnginePorts claims it for the
// whole machine, below the kernel's ephemeral ports, so no other process
// takes one of its ports while the test runs (ENGINE_PORT_REFUSED).
func engineRange(t *testing.T) proto.PortRange {
	t.Helper()
	start, end := testenv.ReserveEnginePorts(t)
	return proto.PortRange{Start: start, End: end}
}
