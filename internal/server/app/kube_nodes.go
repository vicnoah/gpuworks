package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Kubernetes nodes come and go with their cluster: a node scaled away or
// replaced, or one its entry no longer selects (a changed node selector or
// set of node pools), leaves its row offline here for good. The sweep loop
// asks another online agent of the same entry whether such a node still
// exists there and runs one of the entry's agents, and removes the ones that
// do not and run nothing. The server holds no cluster credentials, so the
// question goes through an agent.

const (
	kubeNodeSweepInterval = 5 * time.Minute
	// kubeNodeGoneAfter is how long a node is offline before it is asked
	// about: long enough for an agent pod restart or a node reboot.
	kubeNodeGoneAfter = 15 * time.Minute
)

// clusterNodeLoop runs the sweeps of the nodes that left a cluster: the
// Kubernetes one above, and the Slurm one (package slurmsweep), each with its
// own memory of the nodes it found gone.
func (a *App) clusterNodeLoop(ctx context.Context) {
	t := time.NewTicker(kubeNodeSweepInterval)
	defer t.Stop()
	strikes, kept := map[string]bool{}, map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cutoff := time.Now().UTC().Add(-kubeNodeGoneAfter)
			sweepGoneKubeNodes(ctx, a.log, a.termStore, a.hub.CallNode, cutoff, strikes, kept)
			a.slurmSweep.Sweep(ctx, cutoff)
		}
	}
}

// keptByDeployments is the names of the deployments a refused node deletion
// names (NODE_IN_USE), when err is that refusal. The sweeps that log them
// are the platform's own (store.DeleteNode deletes as
// store.PlatformProcess) and answer no tenant, so every tenant's
// deployments are named in the server log; only an API answer names the
// caller's tenant's alone.
func keptByDeployments(err error) ([]string, bool) {
	var refused *store.InUseError
	if !errors.As(err, &refused) || refused.Code != messages.ErrorNodeInUse {
		return nil, false
	}
	group, _ := refused.Group("deployment")
	names := make([]string, len(group.Items))
	for i, dep := range group.Items {
		names[i] = fmt.Sprintf("%s (#%d)", dep.Name, dep.ID)
	}
	return names, true
}

// nodeCaller is the hub's RPC to a node's agent.
type nodeCaller func(ctx context.Context, uuid, method string, params any) (json.RawMessage, error)

// sweepGoneKubeNodes removes a node only when two sweeps in a row find it
// gone: one answer can catch an agent pod between the deletion and the
// re-creation of a rolling update. strikes holds the nodes the last sweep
// found gone, and kept the gone nodes deployments keep, so that each is logged
// once while it stays so. The nodes due go in one Store.DeleteNodes, a chunk
// per transaction; what the server keeps of a removed node in memory, its
// agent's session included, is forgotten by the deletion's subscribers
// (node_forget.go).
func sweepGoneKubeNodes(ctx context.Context, log *slog.Logger, st *store.Store, call nodeCaller, cutoff time.Time, strikes, kept map[string]bool) {
	nodes, err := st.OfflineKubeNodes(cutoff)
	if err != nil {
		log.Warn("kubernetes node sweep failed", "err", err)
		return
	}
	found := map[string]bool{}
	defer func() {
		for _, marks := range []map[string]bool{strikes, kept} {
			for uuid := range marks {
				if !found[uuid] {
					delete(marks, uuid)
				}
			}
		}
	}()
	var due []store.Node
	for _, node := range nodes {
		if instances, err := st.InstancesForNode(node.ID); err != nil || len(instances) > 0 {
			continue // its instances are the controller's to settle first
		}
		peers, err := st.OnlineKubePeers(node.KubeClusterID, node.ID)
		if err != nil || len(peers) == 0 {
			continue
		}
		var answer proto.KubeNodeExistsResult
		asked := false
		for _, peer := range peers {
			callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			raw, err := call(callCtx, peer.UUID, proto.RPCKubeNodeExists, proto.KubeNodeExistsParams{NodeName: node.KubeNodeName})
			cancel()
			if err == nil && json.Unmarshal(raw, &answer) == nil {
				asked = true
				break
			}
		}
		left := !answer.Exists || (answer.Agent != nil && !*answer.Agent)
		if !asked || !left {
			continue
		}
		found[node.UUID] = true
		if !strikes[node.UUID] {
			strikes[node.UUID] = true
			continue
		}
		delete(strikes, node.UUID)
		due = append(due, node)
	}
	if len(due) == 0 {
		return
	}
	uuids := make([]string, len(due))
	for i, node := range due {
		uuids[i] = node.UUID
	}
	results, err := st.DeleteNodes(uuids)
	if err != nil {
		log.Warn("removing some of the nodes that left their Kubernetes cluster failed", "nodes", len(due), "settled", len(results), "err", err)
	}
	// A node not tried keeps its mark, so the next sweep that finds it gone
	// tries again.
	for _, node := range due[min(len(results), len(due)):] {
		strikes[node.UUID] = true
	}
	for i, res := range results {
		node := due[i]
		if res.Err != nil {
			// A deployment that names the node keeps it, as its instances
			// do: the operator decides what becomes of that deployment.
			if names, ok := keptByDeployments(res.Err); ok {
				if !kept[node.UUID] {
					kept[node.UUID] = true
					log.Info("kept a node that left its Kubernetes cluster: deployments name it", "node", node.UUID, "kube_node", node.KubeNodeName, "deployments", names)
				}
			} else {
				log.Warn("removing a node that left its Kubernetes cluster failed", "node", node.UUID, "err", res.Err)
			}
			continue
		}
		log.Info("removed a node that left its Kubernetes cluster", "node", node.UUID, "kube_node", node.KubeNodeName)
	}
}
