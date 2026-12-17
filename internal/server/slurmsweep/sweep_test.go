package slurmsweep

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeStore lists its nodes as offline until they are deleted, and fails where
// a test says so.
type fakeStore struct {
	nodes        []Node
	cloudNodes   []Node // offline nodes of cloud entries
	cloudErr     error
	listErr      error
	instances    map[uint]bool
	instancesErr map[uint]error
	deleteErr    map[string]error
	stopErr      error
	deleted      []string
	calls        int
}

func (f *fakeStore) OfflineNodes(time.Time) ([]Node, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []Node
	for _, n := range f.nodes {
		gone := false
		for _, d := range f.deleted {
			gone = gone || d == n.UUID
		}
		if !gone {
			out = append(out, n)
		}
	}
	return out, nil
}

func (f *fakeStore) OfflineCloudNodes(time.Time) ([]Node, error) {
	if f.cloudErr != nil {
		return nil, f.cloudErr
	}
	var out []Node
	for _, n := range f.cloudNodes {
		if !slices.Contains(f.deleted, n.UUID) {
			out = append(out, n)
		}
	}
	return out, nil
}

// fakeCloud lists each entry's cloud nodes, or fails for an entry.
type fakeCloud struct {
	names map[uint][]string
	err   map[uint]error
	asked []uint
}

func (c *fakeCloud) NodeNames(_ context.Context, cluster uint) ([]string, error) {
	c.asked = append(c.asked, cluster)
	return c.names[cluster], c.err[cluster]
}

func (f *fakeStore) HasInstances(id uint) (bool, error) { return f.instances[id], f.instancesErr[id] }

// DeleteNodes settles every node it is given, as the store's does within a
// chunk: removed, or the error the node's removal failed with. calls counts
// the calls, so a test sees the sweep remove its nodes in one.
func (f *fakeStore) DeleteNodes(uuids []string) (map[string]error, error) {
	f.calls++
	out := make(map[string]error, len(uuids))
	for _, uuid := range uuids {
		if err := f.deleteErr[uuid]; err != nil {
			out[uuid] = err
			continue
		}
		f.deleted = append(f.deleted, uuid)
		out[uuid] = nil
	}
	return out, f.stopErr
}

func sweeperOver(f *fakeStore) *Sweeper {
	return New(slog.New(slog.DiscardHandler), f, nil)
}

func TestSweepRemovesANodeOnlyOnTheSecondSweepThatFindsItGone(t *testing.T) {
	f := &fakeStore{nodes: []Node{{ID: 1, UUID: "a", SlurmNode: "gpu1"}}}
	s := sweeperOver(f)
	s.Sweep(context.Background(), time.Now())
	if len(f.deleted) != 0 {
		t.Fatalf("removed on the first sweep: %v", f.deleted)
	}
	s.Sweep(context.Background(), time.Now())
	if len(f.deleted) != 1 || f.deleted[0] != "a" {
		t.Fatalf("deleted %v", f.deleted)
	}
	s.Sweep(context.Background(), time.Now())
	if len(f.deleted) != 1 {
		t.Fatalf("a removed node was removed again: %v", f.deleted)
	}
}

func TestSweepLeavesNodesItCannotSettle(t *testing.T) {
	f := &fakeStore{
		nodes:        []Node{{ID: 1, UUID: "busy"}, {ID: 2, UUID: "unreadable"}, {ID: 3, UUID: "stuck"}},
		instances:    map[uint]bool{1: true},
		instancesErr: map[uint]error{2: errors.New("database is locked")},
		deleteErr:    map[string]error{"stuck": errors.New("database is locked")},
	}
	s := sweeperOver(f)
	for i := 0; i < 3; i++ {
		s.Sweep(context.Background(), time.Now())
	}
	if len(f.deleted) != 0 {
		t.Fatalf("deleted %v: a node with instances, an unreadable one or one whose delete failed was dropped", f.deleted)
	}
	// The failed delete is tried again on the next sweep.
	f.deleteErr = nil
	s.Sweep(context.Background(), time.Now())
	if len(f.deleted) != 1 || f.deleted[0] != "stuck" {
		t.Fatalf("deleted %v", f.deleted)
	}
}

func TestAFailedListRemovesNothingAndKeepsWhatTheSweepBeforeFound(t *testing.T) {
	f := &fakeStore{nodes: []Node{{ID: 1, UUID: "a"}}}
	s := sweeperOver(f)
	s.Sweep(context.Background(), time.Now())
	f.listErr = errors.New("database is locked")
	s.Sweep(context.Background(), time.Now())
	if len(f.deleted) != 0 {
		t.Fatalf("a failed list removed %v", f.deleted)
	}
	f.listErr = nil
	s.Sweep(context.Background(), time.Now())
	if len(f.deleted) != 1 {
		t.Fatalf("deleted %v", f.deleted)
	}
}

// The node that left was the last one with an agent (E-HPC, 2026-11-18): no
// agent reports a list without it, so only the cloud can tell it is gone. A
// node the cloud still has stays, however long it is offline; an entry whose
// cloud list fails removes nothing; each entry is asked once a sweep.
func TestACloudEntrysNodeTheCloudNoLongerHasIsRemoved(t *testing.T) {
	f := &fakeStore{cloudNodes: []Node{
		{ID: 1, UUID: "gone", ClusterID: 7, SlurmNode: "compute001"},
		{ID: 2, UUID: "stopped", ClusterID: 7, SlurmNode: "compute002"},
		{ID: 3, UUID: "unknown", ClusterID: 8, SlurmNode: "compute001"},
	}}
	cloud := &fakeCloud{names: map[uint][]string{7: {"compute002", "compute003"}}, err: map[uint]error{8: errors.New("Throttling.User")}}
	s := New(slog.New(slog.DiscardHandler), f, cloud)
	s.Sweep(context.Background(), time.Now())
	if len(f.deleted) != 0 {
		t.Fatalf("removed on the first sweep: %v", f.deleted)
	}
	if !slices.Equal(cloud.asked, []uint{7, 8}) {
		t.Fatalf("asked the cloud about %v; want each entry once", cloud.asked)
	}
	s.Sweep(context.Background(), time.Now())
	if !slices.Equal(f.deleted, []string{"gone"}) {
		t.Fatalf("deleted %v; want only the node the cloud no longer has", f.deleted)
	}
}

// A node found gone from its list is not asked about again in the cloud, and
// is removed once.
func TestANodeGoneFromBothIsRemovedOnce(t *testing.T) {
	n := Node{ID: 1, UUID: "a", ClusterID: 7, SlurmNode: "gpu1"}
	f := &fakeStore{nodes: []Node{n}, cloudNodes: []Node{n}}
	cloud := &fakeCloud{names: map[uint][]string{7: {}}}
	s := New(slog.New(slog.DiscardHandler), f, cloud)
	s.Sweep(context.Background(), time.Now())
	s.Sweep(context.Background(), time.Now())
	if !slices.Equal(f.deleted, []string{"a"}) || len(cloud.asked) != 0 {
		t.Fatalf("deleted %v, asked the cloud %v", f.deleted, cloud.asked)
	}
}

// When the cloud's nodes cannot be read, the list's verdicts still stand.
func TestAFailedCloudReadKeepsTheListsVerdicts(t *testing.T) {
	f := &fakeStore{nodes: []Node{{ID: 1, UUID: "a"}}, cloudErr: errors.New("database is locked")}
	s := New(slog.New(slog.DiscardHandler), f, &fakeCloud{})
	s.Sweep(context.Background(), time.Now())
	s.Sweep(context.Background(), time.Now())
	if !slices.Equal(f.deleted, []string{"a"}) {
		t.Fatalf("deleted %v", f.deleted)
	}
}

// A gone node that deployments name is kept, and said so once while it stays
// so; it is not logged as a failure every sweep.
func TestANodeDeploymentsNameIsKeptAndSaidOnce(t *testing.T) {
	f := &fakeStore{nodes: []Node{{ID: 1, UUID: "kept", ClusterID: 1, SlurmNode: "gpu-1"}},
		deleteErr: map[string]error{"kept": &KeptError{Deployments: []string{"pinned (#7)"}}}}
	var logs bytes.Buffer
	s := New(slog.New(slog.NewTextHandler(&logs, nil)), f, nil)
	for range 5 {
		s.Sweep(context.Background(), time.Now())
	}
	if len(f.deleted) != 0 {
		t.Fatalf("deleted %v", f.deleted)
	}
	if n := strings.Count(logs.String(), "kept a node that left its Slurm cluster"); n != 1 || !strings.Contains(logs.String(), "pinned (#7)") || strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("logs = %s; want one info naming the deployment", logs.String())
	}
}

// The nodes a sweep finds due go in one DeleteNodes call, which deletes them
// a chunk per transaction; a node it did not settle, because the call
// stopped, keeps its mark and is tried again by the next sweep that finds it
// gone.
//
//	go test -count=1 -run '^TestASweepRemovesItsDueNodesInOneCall$' ./internal/server/slurmsweep/
func TestASweepRemovesItsDueNodesInOneCall(t *testing.T) {
	f := &fakeStore{nodes: []Node{{ID: 1, UUID: "a"}, {ID: 2, UUID: "b"}, {ID: 3, UUID: "c"}}}
	s := sweeperOver(f)
	s.Sweep(context.Background(), time.Now())
	s.Sweep(context.Background(), time.Now())
	if f.calls != 1 || !slices.Equal(f.deleted, []string{"a", "b", "c"}) {
		t.Fatalf("%d calls deleted %v, want one call deleting the three", f.calls, f.deleted)
	}

	f = &fakeStore{nodes: []Node{{ID: 1, UUID: "a"}}, stopErr: errors.New("database is locked")}
	s = sweeperOver(f)
	stopped := &stoppingStore{fakeStore: f, stop: true}
	s.store = stopped
	s.Sweep(context.Background(), time.Now())
	s.Sweep(context.Background(), time.Now())
	if len(f.deleted) != 0 {
		t.Fatalf("a stopped call deleted %v", f.deleted)
	}
	stopped.stop = false
	s.Sweep(context.Background(), time.Now())
	if !slices.Equal(f.deleted, []string{"a"}) {
		t.Fatalf("the sweep after the stopped call deleted %v, want the node tried again at once", f.deleted)
	}
}

// stoppingStore is a store whose DeleteNodes stops before settling any
// node while stop is set.
type stoppingStore struct {
	*fakeStore
	stop bool
}

func (s *stoppingStore) DeleteNodes(uuids []string) (map[string]error, error) {
	if s.stop {
		return nil, s.stopErr
	}
	return s.fakeStore.DeleteNodes(uuids)
}
