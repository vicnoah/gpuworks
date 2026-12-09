package app

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/storagemount"
	"gpuworks.ai/gpuworks/internal/proto"
)

// Remounting a storage on demand (ADR 0116 decision 5). A remount closes the
// storage's mount point to new users while it takes the mount off and puts
// the new one on; a user of the storage (an instance about to start, a
// download, a copy, a transfer in or out) passes the mount point's gate just
// before it registers itself where inUse sees it, so a remount either counts
// it as in use or holds it until the new mount is there.

// mountGates are the storages' mount points closed by a remount, and the
// users passing them now; a gate open with nobody passing is not kept. The
// zero value is ready to use.
type mountGates struct {
	mu     sync.Mutex
	points map[string]*mountGate
}

type mountGate struct {
	closed  bool
	passing int
	// changed is closed and replaced whenever closed or passing changes, so
	// waiters see each change.
	changed chan struct{}
}

func (g *mountGates) pointLocked(path string) *mountGate {
	if g.points == nil {
		g.points = map[string]*mountGate{}
	}
	p := g.points[path]
	if p == nil {
		p = &mountGate{changed: make(chan struct{})}
		g.points[path] = p
	}
	return p
}

func (p *mountGate) broadcastLocked() {
	close(p.changed)
	p.changed = make(chan struct{})
}

// settleLocked wakes the waiters of path's gate and forgets the gate once it
// is open with nobody passing, so the map holds only the gates in use.
func (g *mountGates) settleLocked(path string, p *mountGate) {
	p.broadcastLocked()
	if !p.closed && p.passing == 0 && g.points[path] == p {
		delete(g.points, path)
	}
}

// pass waits, at most wait, for mountPoint to be open and counts the caller
// as passing it until the returned function is called. A wait of 0 does not
// wait. errStorageRemounting when it stayed closed.
func (g *mountGates) pass(ctx context.Context, mountPoint string, wait time.Duration) (func(), error) {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		g.mu.Lock()
		p := g.pointLocked(mountPoint)
		if !p.closed {
			p.passing++
			g.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					g.mu.Lock()
					p.passing--
					g.settleLocked(mountPoint, p)
					g.mu.Unlock()
				})
			}, nil
		}
		changed := p.changed
		g.mu.Unlock()
		select {
		case <-changed:
		case <-deadline.C:
			return nil, remountingError(mountPoint)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// close shuts mountPoint to new users and waits, at most wait, for those
// passing it to finish. It returns the function that opens it again; false
// when they did not finish, and the gate is open again.
func (g *mountGates) close(mountPoint string, wait time.Duration) (open func(), ok bool) {
	g.mu.Lock()
	p := g.pointLocked(mountPoint)
	p.closed = true
	p.broadcastLocked()
	g.mu.Unlock()
	open = func() {
		g.mu.Lock()
		p.closed = false
		g.settleLocked(mountPoint, p)
		g.mu.Unlock()
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		g.mu.Lock()
		passing, changed := p.passing, p.changed
		g.mu.Unlock()
		if passing == 0 {
			return open, true
		}
		select {
		case <-changed:
		case <-deadline.C:
			open()
			return nil, false
		}
	}
}

func remountingError(mountPoint string) error {
	return &proto.RPCError{Code: proto.ErrorStorageRemounting,
		Message: fmt.Sprintf("the storage mounted on %s is being remounted; try again", mountPoint)}
}

// remountWait is how long a user waits at a closed mount point.
var remountWait = storagemount.RemountWait(storageMountTimeout)

// mountPointOf is the mount point of the agent-made NFS mount that path lies
// under, "" when it lies under none: only those are ever remounted.
func (s *storageRuntime) mountPointOf(path string) string {
	if s == nil || path == "" {
		return ""
	}
	clean := filepath.Clean(path)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, task := range s.tasks {
		sp := storageSpec(task)
		if (sp.Type == proto.StorageNFS || sp.Type == proto.StorageNFSCache) && !sp.Existing && sp.Path != "" && pathWithin(filepath.Clean(sp.Path), clean) {
			return filepath.Clean(sp.Path)
		}
	}
	return ""
}

// enter passes the gate of the mount point path lies under, waiting at most
// wait while a remount holds it; a path under no remountable mount passes at
// once. The caller registers itself where inUse sees it, then calls the
// returned function. It must not hold its own registration lock (dlMu,
// syncMu, the engine's) while it waits here: the remount takes those to ask
// inUse.
func (s *storageRuntime) enter(ctx context.Context, path string, wait time.Duration) (func(), error) {
	point := s.mountPointOf(path)
	if point == "" {
		return func() {}, nil
	}
	return s.gates.pass(ctx, point, wait)
}

// enterOrPark is enter for a download or copy into target, which registers
// under dlMu once past the gate. It runs on the state sync, which must not
// wait for a remount: at a closed gate the task parks, reports itself pending
// with ErrorStorageRemounting, and the storage check the remount asks for
// retries it. Past the gate, a shared storage whose mount dropped since the
// last check parks the task for the storage (storages_backed.go). parked is
// true when the caller is to stop there.
func (s *storageRuntime) enterOrPark(ctx context.Context, task proto.ModelFileTask, target string, retry bool, report func(proto.ModelFileStatus)) (leave func(), parked bool) {
	leave, err := s.enter(ctx, target, 0)
	if err == nil {
		if !s.backedFor(task) {
			leave()
			if s.park(task, false, retry) {
				s.poke(false)
			}
			return nil, true
		}
		return leave, false
	}
	if s.park(task, false, retry) {
		report(proto.ModelFileStatus{Key: task.Key, State: proto.MFPending, Path: target,
			TransferID: task.TransferID, Acquisition: task.Acquisition, TransferErrorCode: proto.ErrorStorageRemounting})
		s.poke(false)
	}
	return nil, true
}

// enterAll is enter for every path an instance binds, in a fixed order.
func (s *storageRuntime) enterAll(ctx context.Context, paths []string, wait time.Duration) (func(), error) {
	var releases []func()
	release := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	seen := map[string]bool{}
	for _, path := range paths {
		point := s.mountPointOf(path)
		if point == "" || seen[point] {
			continue
		}
		seen[point] = true
		leave, err := s.gates.pass(ctx, point, wait)
		if err != nil {
			release()
			return nil, err
		}
		releases = append(releases, leave)
	}
	return release, nil
}

// rpcRemount remounts one storage with the options it has now. The storage
// check runs right after, so the node reports the new options (or the
// failure) without waiting for the next interval.
func (s *storageRuntime) rpcRemount(ctx context.Context, raw json.RawMessage) (any, error) {
	var p proto.StorageRemountParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if s == nil {
		return nil, errStoragesUnavailable
	}
	s.mu.RLock()
	task, ok := s.tasks[p.StorageID]
	s.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("storage %d is not configured on this node", p.StorageID)
	}
	st, err := s.manager.Remount(ctx, storageSpec(task), s.holdForRemount)
	// The check reports the new options, or the failure, now; it also
	// retries the model-file tasks that parked at the closed mount point.
	s.poke(true)
	if err != nil {
		return nil, err
	}
	return proto.StorageRemountResult{MountOptions: st.MountOptions}, nil
}

// holdForRemount closes mountPoint to new users, waits for those passing it
// to register, and refuses when anything registered under it is still there
// (storagemount.Hold). A user still passing after a mount timeout counts as
// using it.
func (s *storageRuntime) holdForRemount(mountPoint string) (func(), error) {
	open, ok := s.gates.close(mountPoint, storageMountTimeout)
	if !ok || s.inUse(0, mountPoint) {
		if ok {
			open()
		}
		return nil, &proto.RPCError{Code: proto.ErrorStorageRemountInUse,
			Message: "something on the node reads or writes under " + mountPoint}
	}
	return open, nil
}
