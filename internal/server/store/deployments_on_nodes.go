package store

// DeploymentOnNode says a deployment sits on a node (ADR 0090 decision 2):
// it has an instance there in any state, or names the node as its node_id or
// in its stored node_ids list.
type DeploymentOnNode struct {
	DeploymentID uint
	NodeUUID     string
}

// DeploymentsOnNodes is every deployment that sits on one of the nodes, once
// per node, read in bulk and never per node: the nodes over their uuid
// index; their instances, and the deployments whose node_id they are, over
// the node indexes; and the stored node lists that can name a node other than
// the deployment's own node_id (listsOtherNodes). unreadable is the deployments
// whose list read does not decode: it names no node, and the caller says so.
// Nodes not asked about are not returned.
func (s *Store) DeploymentsOnNodes(uuids []string) (pairs []DeploymentOnNode, unreadable []uint, err error) {
	if len(uuids) == 0 {
		return nil, nil, nil
	}
	db := s.reader()
	var nodes []Node
	if err := acrossTenants(db).db.Select("id", "uuid").Where("uuid IN ?", uuids).Find(&nodes).Error; err != nil {
		return nil, nil, err
	}
	if len(nodes) == 0 {
		return nil, nil, nil
	}
	byID := make(map[uint]string, len(nodes))
	ids := make([]uint, 0, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n.UUID
		ids = append(ids, n.ID)
	}
	seen := map[DeploymentOnNode]bool{}
	add := func(deployment, node uint) {
		uuid, ok := byID[node]
		if !ok {
			return
		}
		pair := DeploymentOnNode{DeploymentID: deployment, NodeUUID: uuid}
		if !seen[pair] {
			seen[pair] = true
			pairs = append(pairs, pair)
		}
	}
	var placed []struct{ DeploymentID, NodeID uint }
	if err := acrossTenants(db).db.Raw(`SELECT deployment_id, node_id FROM instances WHERE node_id IN @ids
UNION SELECT id, node_id FROM deployments WHERE node_id IN @ids`, map[string]any{"ids": ids}).Scan(&placed).Error; err != nil {
		return nil, nil, err
	}
	for _, p := range placed {
		add(p.DeploymentID, p.NodeID)
	}
	var listed []struct {
		ID      uint
		NodeIDs string
	}
	if err := acrossTenants(db).db.Model(&Deployment{}).Select("id", "node_ids").
		Where(listsOtherNodes).
		Find(&listed).Error; err != nil {
		return nil, nil, err
	}
	for _, d := range listed {
		stored, err := (&Deployment{NodeIDs: d.NodeIDs}).StoredNodeIDs()
		if err != nil {
			unreadable = append(unreadable, d.ID)
			continue
		}
		for _, node := range stored {
			add(d.ID, node)
		}
	}
	return pairs, unreadable, nil
}
