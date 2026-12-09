package store

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
)

// NodeReferenceError is a refused node deletion: the deployments that run an
// instance on the node or name it among their nodes (Deployment.NodeID,
// NodeIDs). errors.Is(err, ErrReferenced) holds.
type NodeReferenceError struct {
	Deployments []DeploymentReference
}

func (e *NodeReferenceError) Error() string {
	return fmt.Sprintf("%v: node is used by %d deployment(s)", ErrReferenced, len(e.Deployments))
}

func (e *NodeReferenceError) Unwrap() error { return ErrReferenced }

// AllIdle reports whether every deployment that uses the node is stopped with
// no instance row left anywhere (DeploymentReference.Idle).
func (e *NodeReferenceError) AllIdle() bool { return allIdle(e.Deployments) }

// nodeLeavingStates are the instance states that do not keep a node: a row
// only waiting to be removed from it (a replica moved away while it was
// offline keeps its row until the node confirms) goes with the node.
var nodeLeavingStates = []string{proto.InstRemoving, proto.InstPendingRemoval}

// nodeReferences lists the deployments that use any of the nodes in db
// (nodeUsers). The nodes' own leaving rows are not counted as the
// deployments' instances: they go with the nodes, so a stopped deployment
// whose only row is one a dead node will never confirm still goes with it.
func nodeReferences(db *gorm.DB, nodeIDs []uint) ([]DeploymentReference, error) {
	users, err := nodeUsers(db, nodeIDs)
	if err != nil || len(users) == 0 {
		return nil, err
	}
	ids := make([]uint, 0, len(users))
	for id := range users {
		ids = append(ids, id)
	}
	return deploymentReferences(db,
		func(q *gorm.DB) *gorm.DB { return q.Where("id IN ?", ids) },
		func(q *gorm.DB) *gorm.DB {
			return q.Where("NOT (node_id IN ? AND state IN ?)", nodeIDs, nodeLeavingStates)
		})
}

// nodeUsers maps each deployment that uses any of the nodes in db to the
// ones of them it uses: those it has an instance on that is not only
// leaving, and those it names among its nodes (node_id, or its stored node
// list). A deployment naming a node that no longer exists is one the
// controller cannot reconcile, start or tear down any more
// (Controller.reconcileDeployment reads its node first), so naming is use
// even when nothing runs. The node list is the one record of every node a
// deployment's ranks and units run on: every writer of a placement writes it
// too (create, PUT replicas and PD scaling, failover), and an edit does not
// move them. An unreadable list names every node asked about (fail closed).
// Deleting nodes is an operator's or a sweep's action, not a per-event path:
// the instances and node_id are read over their node indexes, and of the
// stored lists only those that can name a node other than the deployment's
// own node_id (listsOtherNodes).
func nodeUsers(db *gorm.DB, nodeIDs []uint) (map[uint][]uint, error) {
	if len(nodeIDs) == 0 {
		return nil, nil
	}
	asked := make(map[uint]bool, len(nodeIDs))
	for _, id := range nodeIDs {
		asked[id] = true
	}
	users := map[uint][]uint{}
	use := func(deployment, node uint) {
		if deployment != 0 && !slices.Contains(users[deployment], node) {
			users[deployment] = append(users[deployment], node)
		}
	}
	var placed []struct{ DeploymentID, NodeID uint }
	if err := acrossTenants(db).db.Raw(`SELECT deployment_id, node_id FROM instances WHERE node_id IN @ids AND state NOT IN @leaving
UNION SELECT id, node_id FROM deployments WHERE node_id IN @ids`,
		map[string]any{"ids": nodeIDs, "leaving": nodeLeavingStates}).Scan(&placed).Error; err != nil {
		return nil, err
	}
	for _, p := range placed {
		use(p.DeploymentID, p.NodeID)
	}
	var listed []Deployment
	if err := acrossTenants(db).db.Select("ID", "NodeIDs").Where(listsOtherNodes).Find(&listed).Error; err != nil {
		return nil, err
	}
	for _, dep := range listed {
		ids, err := dep.StoredNodeIDs()
		if err != nil {
			ids = nodeIDs
		}
		for _, id := range ids {
			if asked[id] {
				use(dep.ID, id)
			}
		}
	}
	return users, nil
}

// listsOtherNodes selects the deployments whose stored node list can name a
// node other than their own node_id. That misses nothing whatever the list's
// encoding - a list of two or more nodes never equals '[' || node_id || ']',
// and one that does names only node_id - and skips every single-node
// deployment, whose list create writes as exactly `[node_id]`; NULL, the
// empty string, null and [] name nothing. The lists are decoded in Go
// (Deployment.StoredNodeIDs), not in SQL.
const listsOtherNodes = "node_ids NOT IN ('', 'null', '[]') AND node_ids <> '[' || node_id || ']'"

// DeleteNode removes a node no deployment uses (DeleteNodeAndDeployments).
// It never deletes a deployment, so who asks decides nothing: its callers
// are the platform's own sweeps and cleanups, and API handlers that answer
// a refusal in the caller's tenant themselves.
func (s *Store) DeleteNode(uuid string) error {
	_, err := s.DeleteNodeAndDeployments(uuid, false, PlatformProcess)
	return err
}

// DeleteNodeAndDeployments removes a node and clears records that point at
// it; its name stays behind in DeletedNode for the statistics it leaves.
// A node any deployment of any tenant uses (nodeReferences) is refused with
// a *NodeReferenceError listing them. With withIdleDeployments those
// deployments go too, in the same transaction, when by may delete them with
// it (Deleter.MayDeleteWith: every one stopped with no instance row left,
// and in by's tenant unless by is a platform administrator); any other
// still refuses the whole deletion, since its instances must be removed
// through the deployment/controller path first (GWKS-558), and another
// tenant's deployments are only a platform administrator's to delete (ADR
// 0099 decision 7). The rule holds in the deletion's own transaction, so a
// deployment made after a read ahead (NodeDeploymentReferences) is never
// deleted by a caller that may not. It returns the deployments it deleted.
func (s *Store) DeleteNodeAndDeployments(uuid string, withIdleDeployments bool, by Deleter) ([]DeploymentReference, error) {
	var nodeID uint
	var removals []InstanceEvent
	var leftWith []string
	var gone map[uint]deletedDeployment
	var deleted []DeploymentReference
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var n Node
		err := acrossTenants(tx).db.Where("uuid = ?", uuid).First(&n).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		refs, err := nodeReferences(tx, []uint{n.ID})
		if err != nil {
			return err
		}
		if len(refs) > 0 {
			refused := &NodeReferenceError{Deployments: refs}
			if !withIdleDeployments || !by.MayDeleteWith(refs) {
				return refused
			}
			gone, deleted = make(map[uint]deletedDeployment, len(refs)), refs
			for _, ref := range refs {
				if gone[ref.ID], err = deleteDeploymentTx(tx, ref.ID); err != nil {
					if errors.Is(err, ErrNotFound) {
						// Somebody deleted it since it was listed: the node
						// is still there, so this is a changed state, not a
						// missing node.
						return ErrStateChanged
					}
					return err
				}
			}
		}
		// Any instance left on the node that is not only leaving belongs to
		// no deployment row; it still keeps the node.
		var instanceCount int64
		if err := acrossTenants(tx).db.Model(&Instance{}).Where("node_id = ? AND state NOT IN ?", n.ID, nodeLeavingStates).Count(&instanceCount).Error; err != nil {
			return err
		}
		if instanceCount > 0 {
			return fmt.Errorf("node %s has %d instance(s); stop deployments before deleting the node", uuid, instanceCount)
		}
		var leaving []Instance
		if err := acrossTenants(tx).db.Where("node_id = ? AND state IN ?", n.ID, nodeLeavingStates).Find(&leaving).Error; err != nil {
			return err
		}
		for i := range leaving {
			removed, err := deleteInstanceRecords(tx, &leaving[i])
			if err != nil {
				return err
			}
			removals = append(removals, removed...)
			leftWith = append(leftWith, leaving[i].UUID)
		}
		if err := checkNoCacheDeletion(acrossTenants(tx).db.Where("node_id = ?", n.ID)); err != nil {
			return err
		}
		if err := deleteNodeStorageRecords(tx, n.ID); err != nil {
			return err
		}
		if err := acrossTenants(tx).db.Where("node_id = ?", n.ID).Delete(&ModelFile{}).Error; err != nil {
			return err
		}
		if err := acrossTenants(tx).db.Where("node_id = ?", n.ID).Delete(&ImageNode{}).Error; err != nil {
			return err
		}
		if err := acrossTenants(tx).db.Where("node_id = ?", n.ID).Delete(&ProviderBootstrapToken{}).Error; err != nil {
			return err
		}
		if err := acrossTenants(tx).db.Where("node_id = ?", n.ID).Delete(&NodeSSHCredential{}).Error; err != nil {
			return err
		}
		if err := acrossTenants(tx).db.Model(&ProviderInstance{}).Where("node_id = ?", n.ID).Update("node_id", 0).Error; err != nil {
			return err
		}
		if err := acrossTenants(tx).db.Where("node_id = ?", n.ID).Delete(&NetworkAttachment{}).Error; err != nil {
			return err
		}
		if err := acrossTenants(tx).db.Where("node_id = ?", n.ID).Delete(&GPU{}).Error; err != nil {
			return err
		}
		if err := acrossTenants(tx).db.Where("node_id = ?", n.ID).Delete(&CardHealthEpisode{}).Error; err != nil {
			return err
		}
		if err := rememberDeletedNode(tx, n, time.Now().UTC()); err != nil {
			return err
		}
		if err := forgetSlurmListedNode(tx, n); err != nil {
			return err
		}
		if err := acrossTenants(tx).db.Delete(&Node{}, n.ID).Error; err != nil {
			return err
		}
		nodeID = n.ID
		return nil
	})
	if err != nil {
		return nil, err
	}
	for depID, rows := range gone {
		s.publishDeletedDeployment(depID, rows)
	}
	for _, ev := range removals {
		s.observe(ev, nil)
	}
	// The rows that went with the node are deleted instances like any
	// other: what is cached by the instance generation (the gateway's
	// routes, wake leases) is stale without them (GWKS-599).
	for _, inst := range leftWith {
		s.Bus.PublishChange("instance", inst, "deleted")
	}
	s.publishNode(uuid, fmt.Sprintf("deleted:%d", nodeID))
	s.publishNodeFleet(nodeID, NodeDeleted)
	return deleted, nil
}

// NodeDeploymentReferences lists the deployments that use any of the nodes
// (nodeReferences): what a deletion of them would be refused for. It is a
// read ahead of the deletion, which checks again in its own transaction.
func (s *Store) NodeDeploymentReferences(nodeIDs ...uint) ([]DeploymentReference, error) {
	return nodeReferences(s.db, nodeIDs)
}
