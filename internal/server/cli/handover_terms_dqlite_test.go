//go:build linux && dqlite && hamatrix

package cli

import (
	"bytes"
	"context"
	"os"
	"regexp"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// thisRun is the part of m's log its current server process wrote.
func (m *clusterServeMember) thisRun() []byte {
	logged, _ := os.ReadFile(m.log)
	from := 0
	for _, line := range bytes.SplitAfter(logged, []byte("\n")) {
		match := logTime.FindSubmatch(line)
		if match != nil {
			if at, err := time.Parse(time.RFC3339Nano, string(match[1])); err == nil && !at.Before(m.began.Add(-time.Second)) {
				return logged[from:]
			}
		}
		from += len(line)
	}
	return nil
}

// leadsNow is the leader m's current process last recorded, and whether m
// is it; 0 before it recorded any.
func (m *clusterServeMember) leadsNow() (uint64, bool) {
	matches := leaderChange.FindAllSubmatch(m.thisRun(), -1)
	if len(matches) == 0 {
		return 0, false
	}
	last := matches[len(matches)-1]
	leader, _ := strconv.ParseUint(string(last[1]), 10, 64)
	return leader, string(last[3]) == "true"
}

// termNow reports whether m's current process runs a leadership term: its
// last term record is a start.
func (m *clusterServeMember) termNow() bool {
	run := m.thisRun()
	starts := termStarted.FindAllIndex(run, -1)
	stops := termStop.FindAllIndex(run, -1)
	if len(starts) == 0 {
		return false
	}
	return len(stops) == 0 || starts[len(starts)-1][0] > stops[len(stops)-1][0]
}

// recordedSince counts the lines of m's logs after since that match re.
func (m *clusterServeMember) recordedSince(re *regexp.Regexp, since time.Time) int {
	n := 0
	for _, path := range m.logs() {
		logged, _ := os.ReadFile(path)
		for _, line := range bytes.Split(logged, []byte("\n")) {
			if !re.Match(line) {
				continue
			}
			match := logTime.FindSubmatch(line)
			if match == nil {
				continue
			}
			if at, err := time.Parse(time.RFC3339Nano, string(match[1])); err == nil && at.After(since) {
				n++
			}
		}
	}
	return n
}

// leadership waits until the members in among (every member when nil) are
// running, name one leader, that one leads with its term running and no
// other runs a term; it returns the leader.
func (c *handoverCluster) leadership(t *testing.T, among []*clusterServeMember, bound time.Duration) *clusterServeMember {
	t.Helper()
	if among == nil {
		among = c.members
	}
	var leader *clusterServeMember
	c.eventually(t, "one leader with its term running", bound, func() bool {
		leader = nil
		var named uint64
		terms := 0
		for _, m := range among {
			if !m.running() || m.frozen.Load() {
				return false
			}
			id, leads := m.leadsNow()
			if id == 0 || named != 0 && id != named {
				return false
			}
			named = id
			if leads {
				if leader != nil {
					return false
				}
				leader = m
			}
			if m.termNow() {
				terms++
			}
		}
		return leader != nil && terms == 1 && leader.termNow()
	})
	return leader
}

// leaderChangedSince reports whether any member recorded a change of the
// database leader after since.
func (c *handoverCluster) leaderChangedSince(since time.Time) bool {
	for _, m := range c.members {
		if m.recordedSince(leaderChange, since) > 0 {
			return true
		}
	}
	return false
}

// followersOf is every member but leader.
func (c *handoverCluster) followersOf(leader *clusterServeMember) []*clusterServeMember {
	var out []*clusterServeMember
	for _, m := range c.members {
		if m != leader {
			out = append(out, m)
		}
	}
	return out
}

// kill ends m's server with SIGKILL, as a host that fails does; its database
// process follows it (Pdeathsig). The entry drops the connections it
// forwarded to m, as the peer of a vanished host eventually sees them end.
func (c *handoverCluster) kill(t *testing.T, m *clusterServeMember) {
	t.Helper()
	if !m.running() {
		t.Fatalf("%s is not running before it is killed", m.name)
	}
	if err := m.server.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	m.awaitExit(t, 30*time.Second)
	c.entry.cut(m.http)
}

// awaitExit waits for m's server process to exit.
func (m *clusterServeMember) awaitExit(t *testing.T, bound time.Duration) error {
	t.Helper()
	select {
	case err := <-m.exited:
		m.exited <- err
		return err
	case <-time.After(bound):
		t.Fatalf("%s did not exit within %s", m.name, bound)
		return nil
	}
}

// restart starts m again after it exited, as its service manager does.
func (c *handoverCluster) restart(t *testing.T, m *clusterServeMember) {
	t.Helper()
	c.launch(m)
	m.awaitStatus(t, "/healthz", 200, 3*time.Minute)
}

// launch starts m's server process for the rest of the cluster's test.
func (c *handoverCluster) launch(m *clusterServeMember) { m.start(c.root) }

// pinAgents makes the agents' next connections go to first (then the
// others) and ends the ones they hold, so every agent session is held by
// first; it waits until each node is online again.
func (c *handoverCluster) pinAgents(t *testing.T, first *clusterServeMember) {
	t.Helper()
	order := []string{first.http}
	for _, m := range c.members {
		if m != first {
			order = append(order, m.http)
		}
	}
	c.entry.prefer(order)
	for _, m := range c.members {
		c.entry.cut(m.http)
	}
	c.agentsOnline(t, 2*time.Minute)
}

// agentsOnline waits until every node is online.
func (c *handoverCluster) agentsOnline(t *testing.T, bound time.Duration) {
	t.Helper()
	for _, a := range c.agents {
		c.eventually(t, a.name+" online", bound, func() bool {
			var node struct {
				State string `json:"state"`
			}
			return c.try("GET", "/api/v1/nodes/"+a.uuid, nil, 200, &node) == nil && node.State == "online"
		})
	}
}

// helperKill ends m's database process with SIGKILL. A server whose
// database process exits while it depends on it exits too
// (cluster.helperDied); its service manager starts it again.
func (c *handoverCluster) helperKill(t *testing.T, m *clusterServeMember) {
	t.Helper()
	if err := syscall.Kill(m.helperPID(t), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	m.awaitExit(t, 30*time.Second)
	c.entry.cut(m.http)
}

// stopped stops m with SIGTERM within a minute.
func stopped(t *testing.T, m *clusterServeMember) {
	t.Helper()
	if err, took := m.stop(t, time.Minute); err != nil {
		t.Fatalf("%s stopped with %v after %s", m.name, err, took)
	}
}

func background() context.Context { return context.Background() }
