package store

import (
	"time"

	"gorm.io/gorm"
)

// setChunk is the most ids one IN list of a set deletion names (ADR 0138
// decision 1): a set larger than this takes one more statement per table
// for each further setChunk items, so the count stays fixed within a
// batch or a reap chunk.
const setChunk = 500

// inChunks calls fn with ids in slices of at most setChunk, in order,
// stopping at the first error.
func inChunks[T any](ids []T, fn func(chunk []T) error) error {
	for start := 0; start < len(ids); start += setChunk {
		if err := fn(ids[start:min(start+setChunk, len(ids))]); err != nil {
			return err
		}
	}
	return nil
}

// deleteInstancesTx removes the instances ids and their per-instance
// payloads in tx, one statement per table however many there are (ADR 0138
// decision 1): one read of the set, one delete of their model-file reads,
// one insert of the INSTANCE_REMOVED events for the cards they held (one
// per tenant among them) and one delete of the rows. Ids that are not there
// are skipped.
//
// Instance events are deliberately NOT deleted: they are append-only history,
// not current state. Deleting a deployment says something about the live
// configuration, not about whether the failure it recorded ever happened - and
// the log store already keeps its copy regardless, so erasing the events left
// the logs of a failure without the events that explain it. Retention bounds
// the table instead (see RetentionSweep).
//
// It returns the rows it deleted, in id order, and the events it wrote, for
// the caller to announce once the transaction commits.
func deleteInstancesTx(tx *gorm.DB, ids []uint) ([]Instance, []InstanceEvent, error) {
	ids = sortedUnique(ids)
	var insts []Instance
	if err := inChunks(ids, func(chunk []uint) error {
		var rows []Instance
		if err := acrossTenants(tx).db.Where("id IN ?", chunk).Order("id").Find(&rows).Error; err != nil {
			return err
		}
		insts = append(insts, rows...)
		return nil
	}); err != nil || len(insts) == 0 {
		return nil, nil, err
	}
	found := make([]uint, len(insts))
	for i, inst := range insts {
		found[i] = inst.ID
	}
	if err := inChunks(found, func(chunk []uint) error {
		return acrossTenants(tx).db.Where("instance_id IN ?", chunk).Delete(&InstanceModelFile{}).Error
	}); err != nil {
		return nil, nil, err
	}
	removed, err := recordInstancesRemoved(tx, insts)
	if err != nil {
		return nil, nil, err
	}
	if err := inChunks(found, func(chunk []uint) error {
		return acrossTenants(tx).db.Where("id IN ?", chunk).Delete(&Instance{}).Error
	}); err != nil {
		return nil, nil, err
	}
	return insts, removed, nil
}

// nodeUUIDsByID is the UUID of each node of ids that is still there, in one
// read; a node already gone has none, and its events are left without a
// node, as nodeUUIDByID leaves them. Nodes are the platform's, so it needs
// no tenant handle.
func nodeUUIDsByID(tx *gorm.DB, ids []uint) (map[uint]string, error) {
	out := make(map[uint]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var nodes []Node
	if err := tx.Select("ID", "UUID").Where("id IN ?", ids).Find(&nodes).Error; err != nil {
		return nil, err
	}
	for _, n := range nodes {
		out[n.ID] = n.UUID
	}
	return out, nil
}

// recordInstancesRemoved writes an INSTANCE_REMOVED residency event for each
// of insts that held cards on a node (residencyEvent), one insert per tenant
// among them. A row read without its tenant takes its deployment's, read
// for all such rows at once, and each event names its node, read likewise.
func recordInstancesRemoved(tx *gorm.DB, insts []Instance) ([]InstanceEvent, error) {
	var unknown, nodeIDs []uint
	for _, inst := range insts {
		if inst.NodeID != 0 && len(instanceGPUIndexes(&inst)) > 0 {
			nodeIDs = append(nodeIDs, inst.NodeID)
			if inst.TenantID == 0 {
				unknown = append(unknown, inst.DeploymentID)
			}
		}
	}
	tenants, err := deploymentTenants(tx, sortedUnique(unknown))
	if err != nil {
		return nil, err
	}
	nodeUUIDs, err := nodeUUIDsByID(tx, sortedUnique(nodeIDs))
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var order []TenantID
	byTenant := map[TenantID][]InstanceEvent{}
	for i := range insts {
		inst := &insts[i]
		gpus := instanceGPUIndexes(inst)
		if inst.NodeID == 0 || len(gpus) == 0 {
			continue
		}
		if inst.DeploymentID == 0 {
			return nil, errEventWithoutDeployment
		}
		tenant := inst.TenantID
		if tenant == 0 {
			if tenant = tenants[inst.DeploymentID]; tenant == 0 {
				return nil, ErrNotFound
			}
		}
		ev, err := residencyEvent(inst, gpus, nodeUUIDs[inst.NodeID], now)
		if err != nil {
			return nil, err
		}
		if _, seen := byTenant[tenant]; !seen {
			order = append(order, tenant)
		}
		byTenant[tenant] = append(byTenant[tenant], ev)
	}
	var out []InstanceEvent
	for _, tenant := range order {
		rows := byTenant[tenant]
		if err := markTenant(tx, tenant).Create(&rows).Error; err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}
