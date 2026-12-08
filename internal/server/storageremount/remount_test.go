package storageremount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/rpccontext"
)

var outdated = Check{Status: proto.CheckWarn, Code: messages.CheckStorageMountOptionsOutdated}

// reader answers the facts it was given, and records what it was asked.
type reader struct {
	nodes map[string]Node
	err   error
	asked []string
}

func (r *reader) RemountNodes(storageID uint, uuids []string) (map[string]Node, error) {
	if storageID != 7 {
		return nil, fmt.Errorf("asked about storage %d", storageID)
	}
	r.asked = uuids
	return r.nodes, r.err
}

// remountable is n nodes named n0, n1, ... that may all be remounted now.
func remountable(n int) (*reader, []string) {
	r := &reader{nodes: map[string]Node{}}
	var uuids []string
	for i := range n {
		uuid := fmt.Sprintf("n%d", i)
		r.nodes[uuid] = Node{Applies: true, Name: uuid, Online: true, Check: outdated}
		uuids = append(uuids, uuid)
	}
	return r, uuids
}

func capable(string, string) bool { return true }

func remounted(string) (json.RawMessage, error) {
	return json.RawMessage(`{"mount_options":"rw,vers=4.1"}`), nil
}

// The decision runs again on the facts read now; nodes it refuses, and nodes
// the reader does not know, are answered without a call, in the order asked.
func TestRemountDecidesEachNodeAgainAndCallsOnlyTheRemountable(t *testing.T) {
	r := &reader{nodes: map[string]Node{
		"ok":      {Applies: true, Name: "ok", Online: true, Check: outdated},
		"busy":    {Applies: true, Name: "busy", Online: true, Check: outdated, Readers: 1},
		"current": {Applies: true, Name: "current", Online: true, Check: Check{Status: proto.CheckPass}},
		"other":   {Name: "Other node"},
	}}
	var called []string
	var mu sync.Mutex
	s := Service{Nodes: r, Capable: capable, Call: func(ctx context.Context, node, method string, params any) (json.RawMessage, error) {
		mu.Lock()
		called = append(called, node)
		mu.Unlock()
		if method != proto.RPCStorageRemount || params != (proto.StorageRemountParams{StorageID: 7}) {
			t.Errorf("call %s %#v", method, params)
		}
		if got := rpccontext.Timeout(ctx, 0); got != CallTimeout {
			t.Errorf("call budget %v, want %v", got, CallTimeout)
		}
		return remounted(node)
	}}
	uuids := []string{"busy", "missing", "ok", "other", "current"}
	got, err := s.Remount(context.Background(), 7, uuids)
	if err != nil {
		t.Fatal(err)
	}
	want := []Result{
		{NodeUUID: "busy", Error: &Refusal{Code: proto.ErrorStorageRemountInUse, Params: map[string]any{"instances": 1},
			Message: "1 running instance(s) read the storage on this node"}},
		{NodeUUID: "missing", Error: &Refusal{Code: messages.ErrorNotFound, Message: "no node missing"}},
		{NodeUUID: "ok", Remounted: true, MountOptions: "rw,vers=4.1"},
		{NodeUUID: "other", Error: &Refusal{Code: messages.ErrorStorageRemountNotApplicable, Message: "the storage does not apply to node Other node"}},
		{NodeUUID: "current", Error: &Refusal{Code: messages.ErrorStorageRemountNotNeeded, Message: "the node's mount needs no remount"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("results\n %+v\nwant\n %+v", got, want)
	}
	if !slices.Equal(called, []string{"ok"}) || !slices.Equal(r.asked, uuids) {
		t.Fatalf("called %v, asked %v", called, r.asked)
	}

	// Without a capability lookup no agent counts as able to remount.
	s.Capable = nil
	if got, err := s.Remount(context.Background(), 7, []string{"ok"}); err != nil || got[0].Error == nil ||
		got[0].Error.Code != messages.ErrorStorageRemountAgentTooOld {
		t.Fatalf("no capability lookup: %+v %v", got, err)
	}
}

// A reader that fails, and a node that may be remounted on a server that
// cannot call nodes, fail the whole request; a request with nothing to call
// does not need node RPC.
func TestRemountFailsTheRequestOnlyWhenItCannotDecideOrCall(t *testing.T) {
	broken := errors.New("database is locked")
	if _, err := (Service{Nodes: &reader{err: broken}}).Remount(context.Background(), 7, []string{"a"}); !errors.Is(err, broken) {
		t.Fatalf("reader error = %v", err)
	}
	r, uuids := remountable(1)
	if _, err := (Service{Nodes: r, Capable: capable}).Remount(context.Background(), 7, uuids); !errors.Is(err, ErrNoNodeRPC) {
		t.Fatalf("no caller = %v", err)
	}
	got, err := (Service{Nodes: r}).Remount(context.Background(), 7, uuids) // nothing to call: the agent cannot
	if err != nil || got[0].Error == nil || got[0].Error.Code != messages.ErrorStorageRemountAgentTooOld {
		t.Fatalf("nothing to call: %+v %v", got, err)
	}
}

// An agent that predates the RPC, an agent's coded refusal, and a call that
// gets no answer each give the node a coded result.
func TestRemountCodesEveryWayACallCanFail(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  json.RawMessage
		err  error
		want *Refusal
	}{
		"unknown method": {err: &proto.RPCError{Code: proto.ErrorRPCUnknownMethod, Message: "unknown method"},
			want: &Refusal{Code: messages.ErrorStorageRemountAgentTooOld, Message: "the node's agent cannot remount a storage; upgrade it"}},
		"refused": {err: &proto.RPCError{Code: proto.ErrorStorageRemountInUse, Message: "in use"},
			want: &Refusal{Code: proto.ErrorStorageRemountInUse, Message: "in use"}},
		"refused with params": {err: &proto.RPCError{Code: proto.ErrorStorageRemountProbeFailed, Message: "no",
			Params: map[string]any{"reason": "unreachable"}},
			want: &Refusal{Code: proto.ErrorStorageRemountProbeFailed, Params: map[string]any{"reason": "unreachable"}, Message: "no"}},
		"timed out": {err: fmt.Errorf("wait: %w", context.DeadlineExceeded),
			want: &Refusal{Code: messages.ErrorGatewayTimeout, Message: "the node did not answer the remount in time: wait: context deadline exceeded"}},
		"uncoded agent error": {err: &proto.RPCError{Message: "boom"},
			want: &Refusal{Code: messages.ErrorBadGateway, Message: "the remount call failed: boom"}},
		"dropped": {err: errors.New("the connection closed"),
			want: &Refusal{Code: messages.ErrorBadGateway, Message: "the remount call failed: the connection closed"}},
		"unreadable answer": {raw: json.RawMessage(`[`),
			want: &Refusal{Code: messages.ErrorBadGateway, Message: "the remount call failed: unexpected end of JSON input"}},
	} {
		r, uuids := remountable(1)
		s := Service{Nodes: r, Capable: capable, Call: func(context.Context, string, string, any) (json.RawMessage, error) { return tc.raw, tc.err }}
		got, err := s.Remount(context.Background(), 7, uuids)
		if err != nil || got[0].Remounted || !reflect.DeepEqual(got[0].Error, tc.want) {
			t.Errorf("%s: %+v %v\n want %+v", name, got, err, tc.want)
		}
	}
}

// Nodes are remounted side by side: a slow node holds only its own slot, so
// the others run (and overlap) while it is still remounting.
func TestRemountRunsNodesSideBySide(t *testing.T) {
	r, uuids := remountable(3) // n0 is slow
	release := make(chan struct{})
	var fast sync.WaitGroup
	fast.Add(2)
	both := make(chan struct{})
	go func() { fast.Wait(); close(both) }()
	s := Service{Nodes: r, Capable: capable, Call: func(ctx context.Context, node, _ string, _ any) (json.RawMessage, error) {
		if node == "n0" {
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return remounted(node)
		}
		fast.Done()
		select { // each fast node waits for the other: they overlap
		case <-both:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return remounted(node)
	}}
	done := make(chan []Result, 1)
	go func() {
		got, err := s.Remount(t.Context(), 7, uuids)
		if err != nil {
			t.Error(err)
		}
		done <- got
	}()
	select {
	case <-both:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("the fast nodes did not run while the slow one was remounting")
	}
	select {
	case got := <-done:
		t.Fatalf("returned before the slow node answered: %+v", got)
	default:
	}
	close(release)
	got := <-done
	for _, res := range got {
		if !res.Remounted {
			t.Errorf("%s: %+v", res.NodeUUID, res.Error)
		}
	}
}

// No more than Parallel calls run at once: while the first ones hold every
// slot, no further call starts.
func TestRemountCapsHowManyNodesRunAtOnce(t *testing.T) {
	const limit = 2
	r, uuids := remountable(6)
	var inFlight, most atomic.Int32
	entered := make(chan string, len(uuids))
	release := make(chan struct{})
	s := Service{Nodes: r, Capable: capable, Parallel: limit, Call: func(_ context.Context, node, _ string, _ any) (json.RawMessage, error) {
		n := inFlight.Add(1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		entered <- node
		<-release
		inFlight.Add(-1)
		return remounted(node)
	}}
	done := make(chan []Result, 1)
	go func() {
		got, _ := s.Remount(context.Background(), 7, uuids)
		done <- got
	}()
	for range limit {
		<-entered
	}
	select { // a correct cap never lets one more in; a broken one does at once
	case node := <-entered:
		close(release)
		t.Fatalf("%s started while %d calls held every slot", node, limit)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	got := <-done
	if len(entered) != len(uuids)-limit || most.Load() != limit {
		t.Fatalf("%d more calls, at most %d at once; want %d and %d", len(entered), most.Load(), len(uuids)-limit, limit)
	}
	for _, res := range got {
		if !res.Remounted {
			t.Errorf("%s: %+v", res.NodeUUID, res.Error)
		}
	}
}

// When the request ends, the calls in flight see it, and nodes not yet sent
// are answered without a call.
func TestRemountStopsSendingWhenTheRequestEnds(t *testing.T) {
	r, uuids := remountable(3)
	ctx, cancel := context.WithCancel(context.Background())
	var called []string
	s := Service{Nodes: r, Capable: capable, Parallel: 1, Call: func(ctx context.Context, node, _ string, _ any) (json.RawMessage, error) {
		called = append(called, node) // Parallel 1: one call at a time
		cancel()
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	got, err := s.Remount(ctx, 7, uuids)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(called, []string{"n0"}) {
		t.Fatalf("called %v after the request ended", called)
	}
	want := []Result{
		{NodeUUID: "n0", Error: &Refusal{Code: messages.ErrorBadGateway, Message: "the remount call failed: context canceled"}},
		{NodeUUID: "n1", Error: &Refusal{Code: messages.ErrorBadGateway, Message: "the remount was not sent: context canceled"}},
		{NodeUUID: "n2", Error: &Refusal{Code: messages.ErrorBadGateway, Message: "the remount was not sent: context canceled"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("results\n %+v\nwant\n %+v", got, want)
	}

	// A request already out of time sends nothing.
	expired, stop := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer stop()
	called = nil
	got, err = s.Remount(expired, 7, uuids[:1])
	if err != nil || len(called) != 0 || !reflect.DeepEqual(got[0].Error, &Refusal{Code: messages.ErrorGatewayTimeout,
		Message: "the request ran out of time before the remount was sent: context deadline exceeded"}) {
		t.Fatalf("expired request: %+v %v, called %v", got, err, called)
	}
}
