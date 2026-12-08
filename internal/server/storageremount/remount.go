package storageremount

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/rpccontext"
)

// Parallel is how many nodes one request remounts at a time.
const Parallel = 16

// CallTimeout bounds one node's remount call: the agent waits up to a mount
// timeout for its storage check and another for a forced remount, up to one
// for the users passing the mount point, then runs four mount commands each
// bounded by one; with the agent's 20 s mount timeout that is 140 s, and the
// check that reports the result follows.
const CallTimeout = 4 * time.Minute

// ErrNoNodeRPC means a node may be remounted but the server cannot call
// nodes.
var ErrNoNodeRPC = errors.New("node RPC is not configured")

// Node is what a remount decision needs to know about one node, read when
// the request is answered.
type Node struct {
	// Applies is whether the storage applies to the node at all.
	Applies bool
	// Name names the node in a refusal.
	Name string
	// Online is whether the node is connected now.
	Online bool
	// Check is the node's mount-options check for the storage.
	Check Check
	// Readers is how many live instances read the storage on the node.
	Readers int
}

// NodeReader reads, now, the facts about the named nodes of a storage. A node
// it does not know is left out of the answer.
type NodeReader interface {
	RemountNodes(storageID uint, uuids []string) (map[string]Node, error)
}

// Caller sends one node an RPC and waits for the answer.
type Caller func(ctx context.Context, nodeUUID, method string, params any) (json.RawMessage, error)

// Capable says whether a node's agent declared a capability.
type Capable func(nodeUUID, capability string) bool

// Result is one requested node's outcome: remounted with the options the
// node now reports, or the refusal.
type Result struct {
	NodeUUID     string
	Remounted    bool
	MountOptions string
	Error        *Refusal
}

// Service answers remount requests. Parallel and CallTimeout default to the
// package constants when zero.
type Service struct {
	Nodes       NodeReader
	Call        Caller
	Capable     Capable
	Parallel    int
	CallTimeout time.Duration
}

// Remount decides every named node again from the facts read now and sends
// the remount to the nodes that may take it, at most Parallel at a time.
// Every node gets a result, in the order asked. A node not yet sent when ctx
// ends is answered with ctx's error instead of being called. uuids must have
// passed InvalidNodes.
func (s Service) Remount(ctx context.Context, storageID uint, uuids []string) ([]Result, error) {
	nodes, err := s.Nodes.RemountNodes(storageID, uuids)
	if err != nil {
		return nil, err
	}
	results := make([]Result, len(uuids))
	var calls []int
	for i, uuid := range uuids {
		results[i].NodeUUID = uuid
		node, ok := nodes[uuid]
		switch {
		case !ok:
			results[i].Error = &Refusal{Code: messages.ErrorNotFound, Message: "no node " + uuid}
		case !node.Applies:
			results[i].Error = &Refusal{Code: messages.ErrorStorageRemountNotApplicable, Message: "the storage does not apply to node " + node.Name}
		default:
			capable := s.Capable != nil && s.Capable(uuid, proto.CapStorageRemount)
			if refusal := Decide(node.Check, node.Online, capable, node.Readers); refusal != nil {
				results[i].Error = refusal
			} else {
				calls = append(calls, i)
			}
		}
	}
	if len(calls) > 0 && s.Call == nil {
		return nil, ErrNoNodeRPC
	}
	s.fanOut(ctx, storageID, results, calls)
	return results, nil
}

// fanOut calls the nodes at results[calls], bounded by Parallel, and waits
// for all of them. Each goroutine writes only its own result.
func (s Service) fanOut(ctx context.Context, storageID uint, results []Result, calls []int) {
	limit := s.Parallel
	if limit <= 0 {
		limit = Parallel
	}
	slots := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for _, i := range calls {
		select {
		case slots <- struct{}{}:
			if ctx.Err() == nil {
				wg.Go(func() {
					defer func() { <-slots }()
					s.callOne(ctx, storageID, &results[i])
				})
				continue
			}
			<-slots
		case <-ctx.Done():
		}
		results[i].Error = notSent(ctx.Err())
	}
	wg.Wait()
}

// callOne sends one node the remount and records how it went: the agent's
// refusal keeps its code and params; a call that did not get an answer is a
// generic gateway failure with the error's text.
func (s Service) callOne(ctx context.Context, storageID uint, res *Result) {
	timeout := s.CallTimeout
	if timeout <= 0 {
		timeout = CallTimeout
	}
	ctx, cancel := rpccontext.WithTimeout(ctx, timeout)
	defer cancel()
	raw, err := s.Call(ctx, res.NodeUUID, proto.RPCStorageRemount, proto.StorageRemountParams{StorageID: storageID})
	if err == nil {
		var out proto.StorageRemountResult
		if err = json.Unmarshal(raw, &out); err == nil {
			res.Remounted, res.MountOptions = true, out.MountOptions
			return
		}
	}
	var refusal *proto.RPCError
	switch {
	case errors.Is(err, proto.ErrRPCUnknownMethod):
		res.Error = agentTooOld()
	case errors.As(err, &refusal) && refusal.Code != "":
		res.Error = &Refusal{Code: refusal.Code, Params: refusal.Params, Message: refusal.Message}
	case errors.Is(err, context.DeadlineExceeded):
		res.Error = &Refusal{Code: messages.ErrorGatewayTimeout, Message: "the node did not answer the remount in time: " + err.Error()}
	default:
		res.Error = &Refusal{Code: messages.ErrorBadGateway, Message: "the remount call failed: " + err.Error()}
	}
}

// notSent answers a node the request ended before reaching.
func notSent(err error) *Refusal {
	if errors.Is(err, context.DeadlineExceeded) {
		return &Refusal{Code: messages.ErrorGatewayTimeout, Message: "the request ran out of time before the remount was sent: " + err.Error()}
	}
	return &Refusal{Code: messages.ErrorBadGateway, Message: "the remount was not sent: " + err.Error()}
}
