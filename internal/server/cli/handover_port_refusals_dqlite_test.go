//go:build linux && dqlite && hamatrix

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// A launch the agent refused because one of its host ports was already
// taken (proto.ErrorEnginePortRefused) started nothing; the server places
// the replica again on another port at once and keeps the refused row, by
// design (docs/adr/0029-deployments-reconcile-as-units.md, the 2026-11-08
// amendment: 失败行照常保留, the failed rows are kept). Counting that row as an instance of its deployment failed a
// fleet that is what was asked for. Only such a row is left out of the
// count, and only once the same deployment runs a replacement; who held the
// port when the row was first seen decides what the round says
// (docs/dev/testing.md, the HA matrix rule for launches refused for a taken
// host port):
//
//   - an instance the server placed on that node in any state but stopped,
//     the same instances the allocator counts as holding their ports: the
//     server handed out a port it already uses, the cell fails;
//   - this test process or a process it started listening on it: every
//     agent has an engine port range of its own, so a listener of ours
//     there is a leaked engine, an allocation outside the agent's range or
//     a fixture bug, and the cell fails;
//   - any other process listening on it: the environment, no letter
//     (NO-DATA, environment);
//   - nobody found: no data on the cell (NO-DATA, holder unknown); never a
//     pass;
//   - the listener probe failed or saw no listener at all: who held the
//     port cannot be told, and the cell fails.
//
// Every row and probe of an event is judged with every refusal first seen
// since the event began, the settle phase before its checks included: each
// of their fleet counts may have relied on leaving the row out
// (eventOutcome). A refusal is charged to the event during which it was
// first seen.

// refusalHolder is who held the port of a refused launch.
type refusalHolder int

const (
	holderUnknown refusalHolder = iota
	holderOwnInstance
	holderHarness
	holderOutside
	// holderProbeFailed is a listener probe that failed or saw no
	// listener at all, this test's own included: not "nobody found".
	holderProbeFailed
)

// portRefusal is one refused launch and who held its port when it was first
// seen.
type portRefusal struct {
	uuid       string
	deployment uint
	node       string
	port       int
	holder     refusalHolder
	// seen is what was found holding the port: the instance, or the
	// listener line of ss -ltnp.
	seen string
	// at is when the row was first seen.
	at time.Time
}

func (r portRefusal) String() string {
	return fmt.Sprintf("the launch %s of deployment %d on node %s was refused for port %d (%s), held by %s", r.uuid, r.deployment, r.node, r.port, proto.ErrorEnginePortRefused, r.seen)
}

// fails reports whether the refusal fails the round: the port was held by
// the server's own instance on that node or by this test process inside an
// agent's own engine range, or the listener probe could not tell.
func (r portRefusal) fails() bool {
	return r.holder == holderOwnInstance || r.holder == holderHarness || r.holder == holderProbeFailed
}

// failure is why a refusal that fails the round fails it.
func (r portRefusal) failure() string {
	if r.holder == holderProbeFailed {
		return r.String() + ": who held the port cannot be told"
	}
	if r.holder == holderHarness {
		return r.String() + ": this test process holds a port in the agent's own engine range (a leaked engine, an allocation outside the range or a fixture bug)"
	}
	return r.String() + ": the server handed out a port it already uses"
}

// outcome is what the refusal makes of the round: nil when it fails the
// round (fails) and is already reported as a fleet problem, noData
// otherwise.
func (r portRefusal) outcome() error {
	switch r.holder {
	case holderOutside:
		return noData{fmt.Errorf("environment: %s", r)}
	case holderUnknown:
		return noData{fmt.Errorf("holder unknown: %s", r)}
	}
	return nil
}

// refusedPort is the port inst's launch was refused for, or 0 when inst is
// not such a launch: failed, no container, and coded ENGINE_PORT_REFUSED.
func refusedPort(inst handoverInstance) int {
	if inst.State != "failed" || inst.ContainerID != "" || len(inst.RuntimeFailure) == 0 {
		return 0
	}
	var failure struct {
		Code   string         `json:"code"`
		Params map[string]any `json:"params"`
		Port   int            `json:"port"`
	}
	if json.Unmarshal(inst.RuntimeFailure, &failure) != nil || failure.Code != proto.ErrorEnginePortRefused {
		return 0
	}
	if failure.Port > 0 {
		return failure.Port
	}
	if port, ok := failure.Params["port"].(float64); ok && port > 0 {
		return int(port)
	}
	return 0
}

// replaced reports whether deployment id runs an instance other than uuid.
func replaced(all []handoverInstance, id uint, uuid string) bool {
	return slices.ContainsFunc(all, func(i handoverInstance) bool {
		return i.DeploymentID == id && i.UUID != uuid && i.State == "running" && i.ContainerID != ""
	})
}

// portListener is the TCP listener on a host port: its ss -ltnp line, and
// whether its process is this test process or one it started.
type portListener struct {
	line string
	ours bool
	// probe is set when ss failed or listed nothing at all.
	probe error
}

// classifyRefusal says who holds port on inst's node: a running instance of
// the server's on that node and port (from all), else the listener listen
// reports for the port, else nobody.
func classifyRefusal(inst handoverInstance, port int, all []handoverInstance, listen func(port int) portListener) portRefusal {
	r := portRefusal{uuid: inst.UUID, deployment: inst.DeploymentID, node: inst.NodeUUID, port: port}
	var elsewhere []string
	for _, other := range all {
		if other.UUID == inst.UUID || !holdsPort(other, port) {
			continue
		}
		if other.NodeUUID == inst.NodeUUID {
			r.holder, r.seen = holderOwnInstance, fmt.Sprintf("instance %s of deployment %d (%s)", other.UUID, other.DeploymentID, other.State)
			return r
		}
		elsewhere = append(elsewhere, fmt.Sprintf("%s on node %s (%s)", other.UUID, other.NodeUUID, other.State))
	}
	switch l := listen(port); {
	case l.probe != nil:
		r.holder, r.seen = holderProbeFailed, "the listener probe failed: "+l.probe.Error()
	case l.line != "" && l.ours:
		r.holder, r.seen = holderHarness, "this test process or one it started (harness): "+l.line
	case l.line != "":
		r.holder, r.seen = holderOutside, "a process outside the platform: "+l.line
	default:
		r.seen = "nobody found (no instance on that node holding the port, no listener)"
	}
	if len(elsewhere) > 0 {
		r.seen += "; given the same port on other nodes: " + strings.Join(elsewhere, ", ")
	}
	return r
}

// holdsPort reports whether inst holds port or was given it to hold: any
// state but stopped, as the allocator counts them
// (network.TakenEnginePorts), a failed row and one pending removal included.
func holdsPort(inst handoverInstance, port int) bool {
	if inst.State == proto.InstStopped {
		return false
	}
	return inst.APIPort == port || slices.Contains(inst.Ports, port)
}

var ssPID = regexp.MustCompile(`pid=(\d+)`)

// hostListener is the TCP listener on port on this host; its line is ""
// when there is none or ss cannot tell.
func hostListener(port int) portListener {
	out, err := exec.Command("ss", "-Hltnp").Output()
	if err != nil {
		return portListener{probe: fmt.Errorf("ss -Hltnp: %w", err)}
	}
	return listenerOn(string(out), port, ourProcess)
}

// listenerOn is listenerIn with ours set when any pid on the port is ours.
func listenerOn(out string, port int, ours func(pid int) bool) portListener {
	l, pids := listenerIn(out, port)
	for _, pid := range pids {
		if ours(pid) {
			l.ours = true
		}
	}
	return l
}

// listenerIn is port's listener in out, the whole output of ss -Hltnp: the
// lines whose local address ends in :port, joined, and every pid they name
// (one process may hold 0.0.0.0:port and another [::]:port; if any of them
// is ours, the holder is). An output with no listener at all is a probe that
// saw nothing, not a free port: this test process itself listens.
func listenerIn(out string, port int) (portListener, []int) {
	if strings.TrimSpace(out) == "" {
		return portListener{probe: errors.New("ss -Hltnp listed no listener at all, not even this test's own")}, nil
	}
	var l portListener
	var pids []int
	suffix := ":" + strconv.Itoa(port)
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || !strings.HasSuffix(f[3], suffix) {
			continue
		}
		joined := strings.Join(f, " ")
		if l.line != "" {
			l.line += " | "
		}
		l.line += joined
		for _, m := range ssPID.FindAllStringSubmatch(joined, -1) {
			if pid, err := strconv.Atoi(m[1]); err == nil && !slices.Contains(pids, pid) {
				pids = append(pids, pid)
			}
		}
	}
	return l, pids
}

// ourProcess reports whether pid is this test process or one it started.
func ourProcess(pid int) bool {
	self := os.Getpid()
	for i := 0; i < 64 && pid > 1; i++ {
		if pid == self {
			return true
		}
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			return false
		}
		// The command name is in parentheses and may hold spaces; the
		// parent pid is the second field after it.
		s := string(stat)
		fields := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
		if len(fields) < 2 {
			return false
		}
		if pid, err = strconv.Atoi(fields[1]); err != nil {
			return false
		}
	}
	return false
}

// portRefusals keeps each refused launch as it was first classified: who
// held the port then, not after it may have gone.
type portRefusals struct {
	mu   sync.Mutex
	seen map[string]portRefusal
}

// first is inst's refusal as it was first seen, classified now if this is
// the first time; logf records it then.
func (p *portRefusals) first(inst handoverInstance, port int, all []handoverInstance, listen func(int) portListener, logf func(string, ...any)) portRefusal {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r, ok := p.seen[inst.UUID]; ok {
		return r
	}
	if p.seen == nil {
		p.seen = map[string]portRefusal{}
	}
	r := classifyRefusal(inst, port, all, listen)
	r.at = time.Now()
	p.seen[inst.UUID] = r
	logf("port refusal first seen at %s: %s", r.at.Format(wallClock), r)
	return r
}

// since is every refusal first seen after t, in the order first seen.
func (p *portRefusals) since(t time.Time) []portRefusal {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []portRefusal
	for _, r := range p.seen {
		if r.at.After(t) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b portRefusal) int { return a.at.Compare(b.at) })
	return out
}

// eventOutcome is a row's or probe's outcome: what its check returned
// (checkErr), judged with the refusals first seen since its event began. A
// real failure stands. A refusal that fails the round (fails) fails every
// row of the event. Any other refusal makes the outcome
// NO-DATA, joined with the check's own NO-DATA record if it had one: the
// row's fleet counts may have passed only because that row was left out.
func eventOutcome(checkErr error, refusals []portRefusal) error {
	prior, isNoData := checkErr.(noData)
	if checkErr != nil && !isNoData {
		return checkErr
	}
	var own, none []string
	for _, r := range refusals {
		if r.fails() {
			own = append(own, r.failure())
			continue
		}
		if nd, ok := r.outcome().(noData); ok {
			none = append(none, nd.err.Error())
		}
	}
	switch {
	case len(own) > 0:
		return errors.New(strings.Join(own, "; "))
	case len(none) == 0:
		return checkErr
	case isNoData:
		none = append([]string{prior.err.Error()}, none...)
	}
	return noData{errors.New(strings.Join(none, "; "))}
}

// probeOutcome is a probe's outcome: a probe has no NO-DATA of its own, so
// any error its check returned fails it, a NO-DATA one included; only the
// refusals first seen since its event began can make it NO-DATA.
func probeOutcome(checkErr error, refusals []portRefusal) error {
	if checkErr != nil {
		if none, ok := checkErr.(noData); ok {
			return fmt.Errorf("a probe has no NO-DATA of its own: %v", none.err)
		}
		return checkErr
	}
	return eventOutcome(nil, refusals)
}

// rowVerdict turns a row's or probe's outcome into what its subtest does:
// fail on a failure, or log line, "NO-DATA <row> <record>", from which the
// cell is judged NO-DATA, neither passed nor failed. Only an outcome that is
// exactly NO-DATA is one; one joined with a real failure fails.
func rowVerdict(row string, err error) (line string, fail error) {
	if err == nil {
		return "", nil
	}
	if none, ok := err.(noData); ok {
		return fmt.Sprintf("NO-DATA %s %v", row, none.err), nil
	}
	return "", err
}

// outcomeSince is eventOutcome with the refusals first seen since
// eventStart.
func (c *handoverCluster) outcomeSince(checkErr error, eventStart time.Time) error {
	return eventOutcome(checkErr, c.refusals.since(eventStart))
}
