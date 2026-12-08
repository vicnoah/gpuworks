package deployment

import (
	"slices"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/deploy"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// sleepHostBacking refuses a sleepable request whose engine would keep more
// host memory behind its GPU memory than one of its nodes has available
// (planning.SleepHostBackingRefusal). Evaluate and create both ask here, with
// the launch configuration they materialized, so a preview refuses what a
// create would.
//
// The GPU memory counted is one card's share: the engine's
// gpu_memory_utilization of the request's memory limit, or of the smallest
// card the request may run on. A request spanning several cards needs more, so
// what is refused here could not have started; a larger request that passes
// is left to start.
func (s *Service) sleepHostBacking(engine string, req *dto.DeployRequest, quick deploy.LaunchConfig, nodes ...*store.Node) error {
	if !req.Sleepable {
		return nil
	}
	return s.sleepHostBackingOn(engine, quick, req.VRAMLimitGiB, req.Placement, nodes...)
}

// sleepHostBackingOn is planning.SleepHostBackingRefusal on each of nodes for
// the engine's share of one card (sleepPoolBytes).
func (s *Service) sleepHostBackingOn(engine string, quick deploy.LaunchConfig, vramLimitGiB float64, placement any, nodes ...*store.Node) error {
	if s.d.HostMemory == nil {
		return nil
	}
	for _, node := range nodes {
		if node == nil {
			continue
		}
		if err := planning.SleepHostBackingRefusal(node, sleepPoolBytes(engine, quick, vramLimitGiB, placement, node), s.d.HostMemory); err != nil {
			return err
		}
	}
	return nil
}

// sleepPoolBytes is the GPU memory one card's engine takes on node: the
// engine's gpu_memory_utilization of the memory limit, or of the smallest
// card the placement may run on there.
func sleepPoolBytes(engine string, quick deploy.LaunchConfig, vramLimitGiB float64, placement any, node *store.Node) int64 {
	share := quick.GPUMemUtil
	if share <= 0 {
		share = deploy.DefaultGPUMemUtil(engine)
	}
	capacity := int64(vramLimitGiB * (1 << 30))
	if capacity <= 0 {
		for _, card := range DeployTargetCards(node, placement) {
			if card.MemoryTotalBytes > 0 && (capacity == 0 || card.MemoryTotalBytes < capacity) {
				capacity = card.MemoryTotalBytes
			}
		}
	}
	return int64(share * float64(capacity))
}

// CheckEditSleepHostBacking is the create's host-backing rule for an edit of
// stored (nil for a create preview), with quick the launch configuration req
// materializes to and target the node the edited single-node deployment is
// placed on (the pin, or where it runs; nil while it is unplaced). The edit
// and its preview (Evaluate with a deployment id) decide with this one
// function.
//
// The nodes judged are every node the edited deployment runs on
// (editSleepNodes). A deployment that already sleeps is not judged again on
// a node it stays on at a share that does not grow: its own engine holds the
// host memory the node no longer reports available there, so judging it
// would refuse what runs. Moved to another node, or with a larger share
// (gpu_memory_utilization, vram_limit_gib or the cards it may take), it
// starts an engine no memory is held for, and is judged as a create is
// (GWKS-622). The edit's preview judges what the edit does.
func (s *Service) CheckEditSleepHostBacking(engine string, req *dto.DeployRequest, quick deploy.LaunchConfig, stored *store.Deployment, target *store.Node) error {
	if stored == nil {
		return s.sleepHostBacking(engine, req, quick, target)
	}
	if !req.Sleepable || s.d.HostMemory == nil {
		return nil
	}
	nodes, err := s.editSleepNodes(stored, target)
	if err != nil {
		return internal(err)
	}
	if stored.Sleepable && editStaysOnItsNodes(stored, target) {
		grows, err := sleepShareGrows(engine, req, quick, stored, nodes)
		if err != nil {
			return internal(err)
		}
		if !grows {
			return nil
		}
	}
	if err := s.sleepHostBacking(engine, req, quick, nodes...); err != nil {
		return conflict(err)
	}
	return nil
}

// editSleepNodes are the nodes an edited deployment runs on: a multi-node or
// PD deployment's stored ranks; a single-node deployment's target and, while
// the edit keeps it where it is, the nodes its replicas run on (a replica of
// an automatic placement may run on another node than the deployment's
// own). A single-node create is judged on the node it is placed on alone: it
// has no replicas yet.
func (s *Service) editSleepNodes(stored *store.Deployment, target *store.Node) ([]*store.Node, error) {
	var ids []uint
	if multi, err := multiNodeShape(stored); err != nil {
		return nil, err
	} else if multi {
		ids = stored.NodeIDList()
	} else {
		if target != nil {
			ids = append(ids, target.ID)
		}
		if editStaysOnItsNodes(stored, target) {
			insts, err := s.d.Store.InstancesForDeployment(stored.ID)
			if err != nil {
				return nil, err
			}
			for _, inst := range insts {
				if inst.NodeID != 0 && !slices.Contains(ids, inst.NodeID) {
					ids = append(ids, inst.NodeID)
				}
			}
		}
	}
	nodes := make([]*store.Node, 0, len(ids))
	for _, id := range ids {
		if target != nil && id == target.ID {
			nodes = append(nodes, target)
			continue
		}
		node, err := s.d.Store.NodeByID(id)
		if err != nil {
			return nil, err
		}
		if withGPUs, err := s.d.Store.NodeWithGPUs(node.UUID); err == nil {
			node = withGPUs
		}
		nodes = append(nodes, node)
	}
	return nodes, nil
}

// multiNodeShape reports whether stored names its nodes rank by rank (a
// multi-node or PD deployment): an edit cannot move them.
func multiNodeShape(stored *store.Deployment) (bool, error) {
	pd, err := planning.PDOf(stored.Placement)
	if err != nil {
		return false, err
	}
	return pd != nil || stored.NNodes > 1, nil
}

// editStaysOnItsNodes reports whether the edit keeps stored on the nodes it
// runs on: a multi-node or PD deployment's ranks are not an edit's to move;
// a single-node deployment stays while its node does.
func editStaysOnItsNodes(stored *store.Deployment, target *store.Node) bool {
	if multi, err := multiNodeShape(stored); err == nil && multi {
		return true
	}
	if target == nil {
		return stored.NodeID == 0
	}
	return target.ID == stored.NodeID
}

// sleepShareGrows reports whether the edit's engine takes more GPU memory,
// on any of nodes, than stored's engine takes there.
func sleepShareGrows(engine string, req *dto.DeployRequest, quick deploy.LaunchConfig, stored *store.Deployment, nodes []*store.Node) (bool, error) {
	storedQuick, err := StoredLaunchConfig(stored)
	if err != nil {
		return false, err
	}
	storedLimit := float64(stored.VRAMLimitBytes) / (1 << 30)
	for _, node := range nodes {
		if node == nil {
			continue
		}
		if sleepPoolBytes(engine, quick, req.VRAMLimitGiB, req.Placement, node) > sleepPoolBytes(engine, storedQuick, storedLimit, stored.Placement, node) {
			return true, nil
		}
	}
	return false, nil
}

// CheckStartSleepHostBacking is the create's host-backing rule for starting
// dep, a stopped deployment as it will start (an edit with start passes the
// edited row): POST /deployments/{id}/start and an edit with start ask here.
// A stopped deployment's instances are gone, so no engine of its holds any
// host memory and the exemption CheckEditSleepHostBacking gives a sleeping
// deployment on its own nodes does not hold: it is judged on every node it
// starts on (editSleepNodes), as a create is (GWKS-646). A deployment that is
// not stopped starts nothing and is not judged.
func (s *Service) CheckStartSleepHostBacking(dep *store.Deployment) error {
	if dep == nil || dep.State != store.DeployStopped || !dep.Sleepable || s.d.HostMemory == nil {
		return nil
	}
	var target *store.Node
	if dep.NodeID != 0 {
		node, err := s.d.Store.NodeByID(dep.NodeID)
		if err != nil {
			return internal(err)
		}
		if withGPUs, err := s.d.Store.NodeWithGPUs(node.UUID); err == nil {
			node = withGPUs
		}
		target = node
	}
	nodes, err := s.editSleepNodes(dep, target)
	if err != nil {
		return internal(err)
	}
	quick, err := StoredLaunchConfig(dep)
	if err != nil {
		return internal(err)
	}
	if err := s.sleepHostBackingOn(dep.Engine, quick, float64(dep.VRAMLimitBytes)/(1<<30), dep.Placement, nodes...); err != nil {
		return conflict(err)
	}
	return nil
}
