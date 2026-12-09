package testenv

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/network"
)

// TestOwnEnginePortsAreDisjointPerNode holds WithOwnEnginePorts: each node
// that asks reports a range of its own, as an agent started with
// --engine-ports does, no two of them overlap, and a node that does not ask
// reports none and keeps the server's.
//
//	go test ./internal/testenv -count=1 -run '^TestOwnEnginePortsAreDisjointPerNode$'
func TestOwnEnginePortsAreDisjointPerNode(t *testing.T) {
	e := New(t)
	a := e.AddNode("own-a", WithOwnEnginePorts())
	b := e.AddNode("own-b", WithOwnEnginePorts())
	plain := e.AddNode("plain")
	reported := func(n *Node) (*proto.PortRange, bool) {
		node, err := e.Store().NodeByUUID(n.UUID)
		if err != nil || node == nil {
			return nil, false
		}
		inv := network.Inventory(*node)
		if inv == nil {
			return nil, false
		}
		return inv.EnginePortRange, true
	}
	var ra, rb *proto.PortRange
	if !e.EventuallyNoFail(30*time.Second, func() bool {
		var okA, okB, okPlain bool
		ra, okA = reported(a)
		rb, okB = reported(b)
		_, okPlain = reported(plain)
		return okA && okB && okPlain && ra != nil && rb != nil
	}) {
		t.Fatalf("the nodes did not report their own ranges: a %v, b %v", ra, rb)
	}
	if *ra != *a.enginePorts || *rb != *b.enginePorts {
		t.Fatalf("reported a %v b %v, reserved a %v b %v", ra, rb, a.enginePorts, b.enginePorts)
	}
	if !ra.Valid() || !rb.Valid() || ra.Start <= rb.End && rb.Start <= ra.End {
		t.Fatalf("the nodes' own ranges overlap or are not valid: a %v, b %v", ra, rb)
	}
	if r, _ := reported(plain); r != nil || plain.enginePorts != nil {
		t.Fatalf("a node that did not ask reports a range of its own: %v", r)
	}
	// No node range touches the server's own engine range, which the node
	// that did not ask is placed from, nor a port the server or anything
	// else in this process listens on: a listener in a node's range would
	// make a launch there refused by the harness again.
	server := proto.PortRange{Start: e.portStart, End: e.portStart + testEnginePortRangeSize - 1}
	if e.portStart == 0 || overlaps(*ra, server) || overlaps(*rb, server) {
		t.Fatalf("a node range overlaps the server's engine range %v: a %v, b %v", server, ra, rb)
	}
	listening, err := ownListeningPorts()
	if err != nil {
		t.Fatalf("list this process's listeners: %v", err)
	}
	if len(listening) == 0 {
		t.Fatal("found no listener of this process, not even the server's")
	}
	for _, port := range listening {
		for _, r := range []proto.PortRange{*ra, *rb} {
			if port >= r.Start && port <= r.End {
				t.Fatalf("this process listens on %d, inside the node range %v (listeners %v)", port, r, listening)
			}
		}
	}
}

func overlaps(a, b proto.PortRange) bool { return a.Start <= b.End && b.Start <= a.End }

// ownListeningPorts is every TCP port this process listens on, read from
// /proc: its socket inodes, matched against the listening sockets.
func ownListeningPorts() ([]int, error) {
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return nil, err
	}
	inodes := map[string]bool{}
	for _, fd := range fds {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name()))
		if err == nil && strings.HasPrefix(target, "socket:[") {
			inodes[strings.TrimSuffix(strings.TrimPrefix(target, "socket:["), "]")] = true
		}
	}
	var ports []int
	for _, table := range []string{"/proc/self/net/tcp", "/proc/self/net/tcp6"} {
		raw, err := os.ReadFile(table)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n")[1:] {
			f := strings.Fields(line)
			// local_address st ... inode; st 0A is LISTEN.
			if len(f) < 10 || f[3] != "0A" || !inodes[f[9]] {
				continue
			}
			_, hexPort, ok := strings.Cut(f[1], ":")
			if !ok {
				continue
			}
			port, err := strconv.ParseInt(hexPort, 16, 32)
			if err == nil {
				ports = append(ports, int(port))
			}
		}
	}
	return ports, nil
}
