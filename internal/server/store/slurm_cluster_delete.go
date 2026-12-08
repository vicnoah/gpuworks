package store

import (
	"gpuworks.ai/gpuworks/internal/proto"
)

// SlurmDeleteBlockers is what keeps an entry from being deleted together
// with its nodes: agents of it that are connected, nodes of it that hold
// instances (a row only waiting to be removed does not count: the node's
// deletion takes it along), and the deployments that name a node of it
// (nodeUsers; the deletion refuses them with SLURM_CLUSTER_NODES_IN_USE).
// Deployments is counted only for an entry neither of the others blocks.
type SlurmDeleteBlockers struct {
	Online      int
	Instances   int
	Deployments int
}

// SlurmClusterDeleteBlockers counts, for each of the given entries (every
// entry with nodes when none is given), what blocks deleting it with its
// nodes. Two grouped queries however many entries and nodes there are, both,
// for given entries, over the unique node index's `slurm_cluster_id > 0`
// predicate; then, only for the entries those leave unblocked (every agent
// gone and no instance: an entry being taken down), their nodes over the
// same index and the deployments that name them (nodeUsers). An entry with
// no blocker is absent from the answer.
func (s *Store) SlurmClusterDeleteBlockers(clusterIDs ...uint) (map[uint]SlurmDeleteBlockers, error) {
	out := map[uint]SlurmDeleteBlockers{}
	type count struct {
		SlurmClusterID uint
		N              int
	}
	var online, held []count
	q := acrossTenants(s.reader()).db.Table("nodes").Select("slurm_cluster_id, count(*) AS n").
		Where("slurm_cluster_id > 0 AND state = ?", NodeStateOnline).Group("slurm_cluster_id")
	if len(clusterIDs) > 0 {
		q = q.Where("slurm_cluster_id IN ?", clusterIDs)
	}
	if err := q.Scan(&online).Error; err != nil {
		return nil, err
	}
	q = acrossTenants(s.reader()).db.Table("nodes").Select("nodes.slurm_cluster_id AS slurm_cluster_id, count(DISTINCT nodes.id) AS n").
		Joins("JOIN instances ON instances.node_id = nodes.id AND instances.state NOT IN ?", []string{proto.InstRemoving, proto.InstPendingRemoval}).
		Where("nodes.slurm_cluster_id > 0").Group("nodes.slurm_cluster_id")
	if len(clusterIDs) > 0 {
		q = q.Where("nodes.slurm_cluster_id IN ?", clusterIDs)
	}
	if err := q.Scan(&held).Error; err != nil {
		return nil, err
	}
	for _, r := range online {
		b := out[r.SlurmClusterID]
		b.Online = r.N
		out[r.SlurmClusterID] = b
	}
	for _, r := range held {
		b := out[r.SlurmClusterID]
		b.Instances = r.N
		out[r.SlurmClusterID] = b
	}
	named, err := s.slurmNodeDeployments(clusterIDs, out)
	if err != nil {
		return nil, err
	}
	for id, n := range named {
		b := out[id]
		b.Deployments = n
		out[id] = b
	}
	return out, nil
}

// slurmNodeDeployments counts, for each of the entries asked about (every
// entry when none is) that blocked does not hold, the deployments that name
// one of its nodes, each deployment once per entry.
func (s *Store) slurmNodeDeployments(clusterIDs []uint, blocked map[uint]SlurmDeleteBlockers) (map[uint]int, error) {
	db := s.reader()
	q := db.Model(&Node{}).Select("id", "slurm_cluster_id").Where("slurm_cluster_id > 0")
	if len(clusterIDs) > 0 {
		q = q.Where("slurm_cluster_id IN ?", clusterIDs)
	}
	if len(blocked) > 0 {
		skip := make([]uint, 0, len(blocked))
		for id := range blocked {
			skip = append(skip, id)
		}
		q = q.Where("slurm_cluster_id NOT IN ?", skip)
	}
	var nodes []Node
	if err := q.Find(&nodes).Error; err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, nil
	}
	clusterOf := make(map[uint]uint, len(nodes))
	ids := make([]uint, len(nodes))
	for i, n := range nodes {
		clusterOf[n.ID], ids[i] = n.SlurmClusterID, n.ID
	}
	users, err := nodeUsers(db, ids)
	if err != nil {
		return nil, err
	}
	out := map[uint]int{}
	for _, used := range users {
		counted := map[uint]bool{}
		for _, node := range used {
			if cluster := clusterOf[node]; !counted[cluster] {
				counted[cluster] = true
				out[cluster]++
			}
		}
	}
	return out, nil
}

// SlurmClusterNodes lists the nodes of an entry.
func (s *Store) SlurmClusterNodes(clusterID uint) ([]Node, error) {
	var nodes []Node
	err := s.reader().Where("slurm_cluster_id > 0 AND slurm_cluster_id = ?", clusterID).Order("id").Find(&nodes).Error
	return nodes, err
}
