package store

import "gorm.io/gorm"

// instanceEventOf is the timeline entry of inst, before its kind and code are
// set: the instance, its deployment, and the node it is placed on, which the
// row keeps (InstanceEvent.NodeUUID). The node is read by inst.NodeID, not
// from the instance row, so an entry written after the row is gone - the
// removal entry, a late report - still names it.
func instanceEventOf(tx *gorm.DB, inst *Instance) InstanceEvent {
	return InstanceEvent{
		InstanceID: inst.ID, InstanceUUID: inst.UUID, DeploymentID: inst.DeploymentID,
		NodeUUID: nodeUUIDByID(tx, inst.NodeID),
	}
}

// nodeUUIDByID is the UUID of the node id names, by its primary key; empty for
// 0 (an instance not placed yet), an unknown id, or a failed read. The entry
// is then left without a node rather than failing the write it rides on.
func nodeUUIDByID(tx *gorm.DB, id uint) string {
	if id == 0 {
		return ""
	}
	var uuids []string
	if tx.Raw(nodeUUIDByIDQuery, id).Scan(&uuids).Error != nil || len(uuids) == 0 {
		return ""
	}
	return uuids[0]
}

// nodeUUIDByIDQuery reads one node by its primary key. Nodes are the
// platform's, not a tenant's, so it needs no tenant handle.
const nodeUUIDByIDQuery = `SELECT uuid FROM nodes WHERE id = ?`

// EventNodes names the node each of a page of timeline entries was written
// on, in the order of evs: the node the row recorded (InstanceEvent.NodeUUID),
// or, for a row written before it recorded one, the node its instance is
// still placed on. An instance keeps its node for its whole life, so the live
// row answers for its older entries too; once it is deleted, such an entry has
// no node and is left empty rather than guessed. A node deleted since is named
// as it was when it was deleted.
//
// The cost is the page's: one read of the nodes and instances the page names
// by their unique indexes, and one of the deleted nodes still unnamed.
func (s *Store) EventNodes(evs []InstanceEvent) ([]NodeRef, error) {
	out := make([]NodeRef, len(evs))
	var nodeUUIDs, instanceUUIDs []string
	seenNode, seenInstance := map[string]bool{}, map[string]bool{}
	for _, ev := range evs {
		switch {
		case ev.NodeUUID != "":
			if !seenNode[ev.NodeUUID] {
				seenNode[ev.NodeUUID] = true
				nodeUUIDs = append(nodeUUIDs, ev.NodeUUID)
			}
		case ev.InstanceUUID != "":
			if !seenInstance[ev.InstanceUUID] {
				seenInstance[ev.InstanceUUID] = true
				instanceUUIDs = append(instanceUUIDs, ev.InstanceUUID)
			}
		}
	}
	if len(nodeUUIDs) == 0 && len(instanceUUIDs) == 0 {
		return out, nil
	}
	byUUID, byInstance, err := s.EventNodeRefs(nodeUUIDs, instanceUUIDs)
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, uuid := range nodeUUIDs {
		if _, ok := byUUID[uuid]; !ok {
			gone = append(gone, uuid)
		}
	}
	deleted, err := s.DeletedNodes(gone)
	if err != nil {
		return nil, err
	}
	for i, ev := range evs {
		switch {
		case ev.NodeUUID != "":
			ref, ok := byUUID[ev.NodeUUID]
			if !ok {
				ref = NodeRef{UUID: ev.NodeUUID, Name: deleted[ev.NodeUUID].Name}
			}
			out[i] = ref
		case ev.InstanceUUID != "":
			out[i] = byInstance[ev.InstanceUUID]
		}
	}
	return out, nil
}
