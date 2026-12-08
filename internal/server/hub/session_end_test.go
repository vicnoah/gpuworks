package hub

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-yamux/v5"
)

// A session ends only through End (ADR 0110 decision 1): no exported Close is
// left for a caller to end it some other way.
//
//	go test ./internal/server/hub -count=1 -run '^TestSessionHasNoCloseBesideEnd$'
func TestSessionHasNoCloseBesideEnd(t *testing.T) {
	if _, ok := reflect.TypeOf(&Session{}).MethodByName("Close"); ok {
		t.Fatal("Session has an exported Close: every end goes through End(reason)")
	}
}

// laneLevelCloses are the functions outside session_end.go that may close a
// lane they were handed, by name: a retirement that cannot start or whose
// lane carries no stream any more. Each closes only a lane already taken off
// its session.
var laneLevelCloses = map[string]bool{
	"Session.retireLane":       true,
	"Session.drainRetiredLane": true,
}

// sessionConnectionCloses lists, as "file: Recv.Func", every call in src that
// closes one of a session's connections outside End: Close on a session's
// ysess, ctrl or data field, or on a value taken from one of them or from its
// lanes, in the same function.
//
// It reads syntax only, matching field names, not types. Known blind spots:
// a value bound with var (var l = s.data), a method value (f :=
// s.ysess.Close), a lane passed in as a parameter, a session's yamux closed
// through a local variable before it becomes the session's field
// (acceptYamuxServerAs), and Reset or GoAway rather than Close. Another type
// with a field of one of these names would be a false positive; change the
// pattern then, do not add an exception.
func sessionConnectionCloses(fset *token.FileSet, file *ast.File, name string) []string {
	var found []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		where := fn.Name.Name
		if fn.Recv != nil && len(fn.Recv.List) == 1 {
			if star, ok := fn.Recv.List[0].Type.(*ast.StarExpr); ok {
				if id, ok := star.X.(*ast.Ident); ok {
					where = id.Name + "." + where
				}
			}
		}
		if laneLevelCloses[where] {
			continue
		}
		// Names bound in this function to a session connection.
		taken := map[string]bool{}
		isConnField := func(e ast.Expr) bool {
			sel, ok := e.(*ast.SelectorExpr)
			return ok && (sel.Sel.Name == "ysess" || sel.Sel.Name == "ctrl" || sel.Sel.Name == "data")
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for i, rhs := range x.Rhs {
					if i < len(x.Lhs) && isConnField(rhs) {
						if id, ok := x.Lhs[i].(*ast.Ident); ok {
							taken[id.Name] = true
						}
					}
				}
			case *ast.RangeStmt:
				if sel, ok := x.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "lanes" {
					if id, ok := x.Key.(*ast.Ident); ok {
						taken[id.Name] = true
					}
				}
			}
			return true
		})
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Close" {
				return true
			}
			id, isIdent := sel.X.(*ast.Ident)
			if isConnField(sel.X) || (isIdent && taken[id.Name]) {
				found = append(found, name+": "+where+" at "+fset.Position(call.Pos()).String())
			}
			return true
		})
	}
	return found
}

// Nothing but End closes a session's ctrl, its yamux or its data lanes (ADR
// 0110, verification "structure"): a second place that did would decide the
// lane's fate by itself again, which is how GWKS-655 closed a lane End would
// have retired. The lane-level functions are listed by name.
//
//	go test ./internal/server/hub -count=1 -run '^TestOnlyEndClosesASessionsConnections$'
func TestOnlyEndClosesASessionsConnections(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var found []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || name == "session_end.go" {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found = append(found, sessionConnectionCloses(fset, file, name)...)
	}
	sort.Strings(found)
	if len(found) != 0 {
		t.Fatalf("session connections closed outside End:\n%s", strings.Join(found, "\n"))
	}

	// The check sees each form it looks for.
	const src = `package hub
func (s *Session) a() { _ = s.ysess.Close() }
func (s *Session) b() { lane := s.data; _ = lane.Close() }
func (s *Session) c() { for l := range s.lanes { _ = l.Close() } }
func (s *Session) d() { _ = s.ctrl.Close() }
func (s *Session) retireLane() { lane := s.data; _ = lane.Close() }
`
	file, err := parser.ParseFile(fset, "probe.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := sessionConnectionCloses(fset, file, "probe.go"); len(got) != 4 {
		t.Fatalf("the check found %d of the 4 closes in the probe: %q", len(got), got)
	}
}

// Every reason declared in the files that name them (an end* or retire*
// string constant) has a row in the policy table, so no end falls back to
// the zero policy by accident, and the table names nothing else.
//
//	go test ./internal/server/hub -count=1 -run '^TestEveryEndReasonHasAPolicy$'
func TestEveryEndReasonHasAPolicy(t *testing.T) {
	fset := token.NewFileSet()
	declared := map[string]bool{}
	for _, name := range []string{"session_end.go", "lane_retire.go"} {
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, id := range vs.Names {
					lit, isString := (ast.Expr)(nil), false
					if i < len(vs.Values) {
						lit = vs.Values[i]
						bl, ok := lit.(*ast.BasicLit)
						isString = ok && bl.Kind == token.STRING
					}
					if isString && (strings.HasPrefix(id.Name, "end") || strings.HasPrefix(id.Name, "retire")) {
						v, err := strconv.Unquote(lit.(*ast.BasicLit).Value)
						if err != nil {
							t.Fatal(err)
						}
						declared[v] = true
					}
				}
			}
		}
	}
	if len(declared) < 9 {
		t.Fatalf("found only %d reasons in the source: %v", len(declared), declared)
	}
	for reason := range declared {
		if _, ok := endPolicies[reason]; !ok {
			t.Errorf("end reason %q has no policy", reason)
		}
	}
	for reason := range endPolicies {
		if !declared[reason] {
			t.Errorf("the policy table names %q, which no constant declares", reason)
		}
	}
}

// Only the ctrl stream's own write deadline ends a session as
// ctrl_write_timeout, which closes its lane; every other write failure,
// the connection-level timeouts included, is ctrl_write_failed, which retires
// it like the read loop's session_closed does. Otherwise one connection loss
// would close or retire the lane depending on whether a write or the read
// loop saw it first. The values are go-yamux v5's, bare and as forceClose
// wraps them for every stream of a closed session.
//
//	go test ./internal/server/hub -count=1 -run '^TestCtrlWriteEndOnlyTimesOutOnTheStreamsOwnDeadline$'
func TestCtrlWriteEndOnlyTimesOutOnTheStreamsOwnDeadline(t *testing.T) {
	closedBy := func(cause error) error {
		return fmt.Errorf("%w: connection closed: %w", yamux.ErrStreamReset, cause)
	}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"the stream's write deadline", yamux.ErrTimeout, endCtrlWriteTimeout},
		{"the stream's write deadline, wrapped", fmt.Errorf("write ctrl: %w", yamux.ErrTimeout), endCtrlWriteTimeout},
		{"a keepalive timeout", yamux.ErrKeepAliveTimeout, endCtrlWriteFailed},
		{"a connection write timeout", yamux.ErrConnectionWriteTimeout, endCtrlWriteFailed},
		{"reset: the connection closed", closedBy(io.EOF), endCtrlWriteFailed},
		{"reset: a keepalive timeout", closedBy(yamux.ErrKeepAliveTimeout), endCtrlWriteFailed},
		{"reset: a connection write timeout", closedBy(yamux.ErrConnectionWriteTimeout), endCtrlWriteFailed},
		{"a closed stream", yamux.ErrStreamClosed, endCtrlWriteFailed},
		{"a session shut down", yamux.ErrSessionShutdown, endCtrlWriteFailed},
		{"a short write", io.ErrShortWrite, endCtrlWriteFailed},
	} {
		if got := ctrlWriteEnd(tc.err); got != tc.want {
			t.Errorf("%s (%v): %q, want %q", tc.name, tc.err, got, tc.want)
		}
	}
}

// A data lane that attaches after its session ended gets the end's policy
// instead of being attached: retired for an agent that declared retirement
// and an end that retires, closed otherwise. Attached, it would stay bound to
// a session no member holds, and the agent would never dial a lane the new
// session can take (GWKS-645). The two production paths that reach attachData
// are covered over real connections in session_end_order_test.go.
//
//	go test ./internal/server/hub -count=1 -run '^TestALaneAttachedAfterTheEndGetsTheEndsPolicy$'
func TestALaneAttachedAfterTheEndGetsTheEndsPolicy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declared bool
		reason   string
		retired  bool
	}{
		{"declared, session_closed", true, retireSessionClosed, true},
		{"declared, ctrl_write_failed", true, endCtrlWriteFailed, true},
		{"declared, leader_changed", true, retireLeaderChanged, true},
		{"declared, session_replaced", true, retireSessionReplaced, true},
		{"declared, ctrl_write_timeout", true, endCtrlWriteTimeout, false},
		{"declared, handshake_failed", true, endHandshakeFailed, false},
		{"declared, revoked", true, endRevoked, false},
		{"not declared, session_closed", false, retireSessionClosed, false},
		{"not declared, leader_changed", false, retireLeaderChanged, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shortRetirePoll(t)
			f := &retireFixture{h: newTestHub(t), log: &retireLog{}}
			f.h.log = slog.New(slog.NewTextHandler(f.log, nil))
			t.Cleanup(f.h.StopSessions)
			uuid, _ := newTestNode(t, f.h.store)
			sess := f.newSession(t, uuid, "sess-a", tc.declared)
			sess.End(tc.reason)

			lane, agent := f.attachLane(t, sess)

			if got := sess.DataLaneState(); got != "none" {
				t.Fatalf("a lane was attached to a session that had ended: state %q", got)
			}
			if tc.retired {
				// No other stream on the late lane: it closes once the
				// agent closed its end of the notice, so it got exactly one.
				waitFor(t, 30*time.Second, func() bool { return len(f.log.lines("data lane retired")) == 1 }, "the late lane's retirement to finish")
				lines := f.log.lines("data lane retiring")
				if len(lines) != 1 || !strings.Contains(lines[0], "reason="+tc.reason) || !strings.Contains(lines[0], "notice=sent") {
					t.Fatalf("retirement lines = %q", lines)
				}
				if n := agent.notices.Load(); n != 1 {
					t.Fatalf("the agent got %d lane.retire notices, want 1", n)
				}
				// No stream on it, so it closes at the next look.
				if !waitClosed(lane) {
					waitFor(t, 5*time.Second, lane.IsClosed, "the retired late lane to close")
				}
				return
			}
			if !waitClosed(lane) {
				t.Fatal("the late lane was not closed")
			}
			if n := agent.notices.Load(); n != 0 {
				t.Fatalf("a closed late lane got %d lane.retire notices", n)
			}
		})
	}
}

// register ends the session it replaces after releasing h.mu (ADR 0110
// decision 1): End must never run under the hub's lock, which every stream
// open, lookup and DropSessions takes. The test holds the old session's lane
// lock, so its End blocks inside register, and meanwhile takes the hub's lock
// itself: if register held it across End, that would block, and the test
// fails at its timeout. Run under -race.
//
//	go test ./internal/server/hub -count=1 -race -run '^TestRegisterEndsTheReplacedSessionOutsideTheHubLock$'
func TestRegisterEndsTheReplacedSessionOutsideTheHubLock(t *testing.T) {
	shortRetirePoll(t)
	f := &retireFixture{h: newTestHub(t), log: &retireLog{}}
	f.h.log = slog.New(slog.NewTextHandler(f.log, nil))
	t.Cleanup(f.h.StopSessions)
	uuid, _ := newTestNode(t, f.h.store)
	old := f.newSession(t, uuid, "sess-a", true)
	f.h.register(old)
	lane, agent := f.attachLane(t, old)
	next := f.newSession(t, uuid, "sess-b", true)
	t.Cleanup(func() { f.h.deregister(next); next.End(endRevoked) })

	// locked reports whether the hub's lock could be taken, and whether next
	// held the node then. The defect it catches holds the lock for the whole
	// End, which the test blocks, so a generous bound misses nothing.
	locked := func() (took, swapped bool) {
		got := make(chan bool, 1)
		go func() {
			f.h.mu.Lock()
			defer f.h.mu.Unlock()
			got <- f.h.sessions[uuid] == next
		}()
		select {
		case swapped = <-got:
			return true, swapped
		case <-time.After(sessionEndWait):
			return false, false
		}
	}

	old.dataMu.Lock()
	done := make(chan struct{})
	go func() {
		f.h.register(next)
		close(done)
	}()
	swapped := false
	for deadline := time.Now().Add(5 * time.Second); !swapped && time.Now().Before(deadline); {
		took, now := locked()
		if !took {
			old.dataMu.Unlock()
			t.Fatal("the hub's lock was held while the replaced session was ending")
		}
		swapped = now
	}
	if !swapped {
		old.dataMu.Unlock()
		t.Fatal("the new session never took the node")
	}
	// register is now in End, blocked on the old session's lane lock; the
	// hub's lock is still free.
	select {
	case <-done:
		old.dataMu.Unlock()
		t.Fatal("register returned before the replaced session ended")
	default:
	}
	if took, _ := locked(); !took {
		old.dataMu.Unlock()
		t.Fatal("the hub's lock was held while the replaced session was ending")
	}
	old.dataMu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("register did not return")
	}
	if got := old.endedFor(); got != retireSessionReplaced {
		t.Fatalf("the replaced session ended for %q, want %q", got, retireSessionReplaced)
	}
	waitFor(t, 30*time.Second, func() bool { return len(f.log.lines("data lane retired")) == 1 }, "the replaced lane's retirement to finish")
	if lines := f.log.lines("data lane retiring"); len(lines) != 1 || !strings.Contains(lines[0], "reason="+retireSessionReplaced) || !strings.Contains(lines[0], "notice=sent") {
		t.Fatalf("retirement lines = %q", lines)
	}
	if n := agent.notices.Load(); n != 1 {
		t.Fatalf("the agent got %d lane.retire notices, want 1", n)
	}
	if !waitClosed(lane) {
		waitFor(t, 5*time.Second, lane.IsClosed, "the replaced lane to close")
	}
}
