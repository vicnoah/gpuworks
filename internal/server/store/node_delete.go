package store

import (
	"slices"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// NodeInUse is a refused node deletion, NODE_IN_USE: the deployments that
// run an instance on the node or name it among their nodes
// (Deployment.NodeID, NodeIDs), and whether by may delete them all with it
// (Deleter.MayDeleteWith). errors.Is(err, ErrReferenced) holds.
func NodeInUse(refs []DeploymentReference, by Deleter) *InUseError {
	return &InUseError{Code: messages.ErrorNodeInUse, Referrers: []ReferrerGroup{deploymentReferrers(refs, &by)},
		Fallback: "deployments use this node; stop or delete them first, or delete the node together with its stopped deployments", Err: ErrReferenced}
}

// NodeHasInstances is a refused node deletion, NODE_DELETE_HAS_INSTANCES:
// count instances other than those only leaving it still run on the node.
func NodeHasInstances(count int) *InUseError {
	return &InUseError{Code: messages.ErrorNodeDeleteHasInstances, Referrers: []ReferrerGroup{{Kind: "instance", Count: count}},
		Fallback: "stop deployments before deleting the node", Err: ErrReferenced}
}

// SlurmClusterNodesInUse is a refused deletion of a Slurm entry with its
// nodes, SLURM_CLUSTER_NODES_IN_USE: the deployments that name its nodes.
// It offers no deletion together with them.
func SlurmClusterNodesInUse(refs []DeploymentReference) *InUseError {
	return &InUseError{Code: messages.ErrorSlurmClusterNodesInUse, Referrers: []ReferrerGroup{deploymentReferrers(refs, nil)},
		Fallback: "deployments name nodes of the cluster: delete them first", Err: ErrReferenced}
}

// nodeLeavingStates are the instance states that do not keep a node: a row
// only waiting to be removed from it (a replica moved away while it was
// offline keeps its row until the node confirms) goes with the node.
var nodeLeavingStates = []string{proto.InstRemoving, proto.InstPendingRemoval}

// nodeReferences lists the deployments that use any of the nodes in db
// (nodeUsers). The nodes' own leaving rows are not counted as the
// deployments' instances: they go with the nodes, so a stopped deployment
// whose only row is one a dead node will never confirm still goes with it.
func nodeReferences(db *gorm.DB, nodeIDs []uint) ([]DeploymentReference, error) {
	refs, _, err := nodeReferenceSet(db, nodeIDs)
	return refs, err
}

// nodeReferenceSet is nodeReferences with, for each deployment, which of
// the nodes it uses (nodeUsers): four queries however many nodes there are.
func nodeReferenceSet(db *gorm.DB, nodeIDs []uint) ([]DeploymentReference, map[uint][]uint, error) {
	users, err := nodeUsers(db, nodeIDs)
	if err != nil || len(users) == 0 {
		return nil, nil, err
	}
	ids := make([]uint, 0, len(users))
	for id := range users {
		ids = append(ids, id)
	}
	refs, err := deploymentReferences(db,
		func(q *gorm.DB) *gorm.DB { return q.Where("id IN ?", ids) },
		func(q *gorm.DB) *gorm.DB {
			return q.Where("NOT (node_id IN ? AND state IN ?)", nodeIDs, nodeLeavingStates)
		})
	return refs, users, err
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
// it, deleteNodesTx with one node; its name stays behind in DeletedNode for
// the statistics it leaves. A node any deployment of any tenant uses
// (nodeReferences) is refused with NODE_IN_USE (NodeInUse) listing them.
// With withIdleDeployments those deployments go too, in the same
// transaction, when by may delete them with it (Deleter.MayDeleteWith: every
// one stopped with no instance row left, and in by's tenant unless by is a
// platform administrator); any other still refuses the whole deletion,
// since its instances must be removed through the deployment/controller path
// first (GWKS-558), and another tenant's deployments are only a platform
// administrator's to delete (ADR 0099 decision 7). The rule holds in the
// deletion's own transaction, so a deployment made after a read ahead
// (NodeDeploymentReferences) is never deleted by a caller that may not. It
// returns the deployments it deleted.
func (s *Store) DeleteNodeAndDeployments(uuid string, withIdleDeployments bool, by Deleter) ([]DeploymentReference, error) {
	results, err := s.deleteNodes([]string{uuid}, nodeDeleteOptions{withIdleDeployments: withIdleDeployments, by: by})
	if err != nil {
		return nil, err
	}
	return results[0].Deployments, results[0].Err
}

// NodeDeploymentReferences lists the deployments that use any of the nodes
// (nodeReferences): what a deletion of them would be refused for. It is a
// preview on the read pool, ahead of the deletion, which decides again in
// its own transaction (ADR 0138 decision 4).
func (s *Store) NodeDeploymentReferences(nodeIDs ...uint) ([]DeploymentReference, error) {
	return nodeReferences(s.reader(), nodeIDs)
}
