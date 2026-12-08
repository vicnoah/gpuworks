package store

import (
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/proto"
)

// RoutingDeployments returns the active deployment rows needed by the proxy's
// in-memory routing table. It deliberately avoids joins and preloads.
func (s *Store) RoutingDeployments() ([]Deployment, error) {
	var rows []Deployment
	err := acrossTenants(s.reader()).db.Where("desired_state = ?", string(DeployActive)).Order("id desc").Find(&rows).Error
	return rows, err
}

// RoutingInstances returns running instance rows for the proxy route table.
func (s *Store) RoutingInstances() ([]Instance, error) {
	var rows []Instance
	err := acrossTenants(s.reader()).db.Where("state = ?", "running").Order("id desc").Find(&rows).Error
	return rows, err
}

// NodeUUIDsByID returns the small node identity map used by proxy routing.
func (s *Store) NodeUUIDsByID() (map[uint]string, error) {
	var rows []Node
	if err := s.reader().Select("id", "uuid").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[uint]string, len(rows))
	for _, row := range rows {
		out[row.ID] = row.UUID
	}
	return out, nil
}

// RoutingNodes is NodeUUIDsByID with each node's runtime driver, in the same
// single read: the proxy's route table needs both, the driver to know which
// engines run as host processes and answer under their host model path.
func (s *Store) RoutingNodes() (uuids map[uint]string, drivers map[uint]string, err error) {
	var rows []Node
	if err := s.reader().Select("id", "uuid", "runtime_driver").Find(&rows).Error; err != nil {
		return nil, nil, err
	}
	uuids = make(map[uint]string, len(rows))
	drivers = make(map[uint]string, len(rows))
	for _, row := range rows {
		uuids[row.ID] = row.UUID
		if row.RuntimeDriver != "" {
			drivers[row.ID] = row.RuntimeDriver
		}
	}
	return uuids, drivers, nil
}

// The list endpoints join every row against nodes, models, model files and
// schedule events. These readers fetch each of those once for the whole list,
// so the query count stays constant as the fleet grows.

// NodeIdentities returns only what is needed to name a node and show its
// connection, newest first as ListNodes orders them: identity, state, labels,
// recovery_phase (Node.ConnectionState shows a node being restored as
// connecting) and last_seen_at (Node.AwaitsReconnection tells a node seen
// before from one never connected). GPUs and credential flags are left out: a list of a thousand
// nodes would otherwise load every GPU row to print a label.
func (s *Store) NodeIdentities() ([]Node, error) {
	var nodes []Node
	err := s.reader().Select(nodeIdentityColumns).Order("id desc").Find(&nodes).Error
	return nodes, err
}

// nodeIdentityColumns are the columns NodeIdentities reads.
var nodeIdentityColumns = []string{"id", "uuid", "name", "hostname", "state", "labels", "recovery_phase", "last_seen_at"}

// NodesForStorageStatus is NodeIdentities with the disk usage each node last
// reported (path_usage and when it was observed): what a storage's per-node
// status, capacity and cache budget are read from, newest first.
func (s *Store) NodesForStorageStatus() ([]Node, error) {
	var nodes []Node
	err := s.reader().Select(append(append([]string(nil), nodeIdentityColumns...), "path_usage", "path_usage_observed_at")).Order("id desc").Find(&nodes).Error
	return nodes, err
}

// ListModelFiles returns every model file, oldest first, so the first row seen
// for a (model, node) pair is the one ModelFileByModelNode returns.
func (s *Store) ListModelFiles() ([]ModelFile, error) {
	var mfs []ModelFile
	err := s.reader().Order("id asc").Find(&mfs).Error
	return mfs, err
}

// FirstScheduleEvents returns each deployment's earliest scheduling event, the
// same row FirstScheduleEvent returns for one deployment.
func (s *Store) FirstScheduleEvents() (map[uint]InstanceEvent, error) {
	var events []InstanceEvent
	firsts := acrossTenants(s.reader()).db.Model(&InstanceEvent{}).Select("MIN(id)").
		Where("kind = ? AND deployment_id <> 0", EventKindSchedule).Group("deployment_id")
	if err := acrossTenants(s.reader()).db.Where("id IN (?)", firsts).Find(&events).Error; err != nil {
		return nil, err
	}
	out := make(map[uint]InstanceEvent, len(events))
	for _, ev := range events {
		out[ev.DeploymentID] = ev
	}
	return out, nil
}

// LatestScheduleEvents is every deployment's newest scheduling event, read in
// one query for a list: what the deployment's placement status shows.
func (s *Store) LatestScheduleEvents() (map[uint]InstanceEvent, error) {
	var events []InstanceEvent
	latest := acrossTenants(s.reader()).db.Model(&InstanceEvent{}).Select("MAX(id)").
		Where("kind = ? AND deployment_id <> 0", EventKindSchedule).Group("deployment_id")
	if err := acrossTenants(s.reader()).db.Where("id IN (?)", latest).Find(&events).Error; err != nil {
		return nil, err
	}
	out := make(map[uint]InstanceEvent, len(events))
	for _, ev := range events {
		out[ev.DeploymentID] = ev
	}
	return out, nil
}

// RecentLatestScheduleEvents is LatestScheduleEvents among the events since
// the time: a deployment's newest scheduling event if it is that recent. It
// reads the id range of the window rather than every scheduling event there
// has been, which is the same answer for a caller that only wants the recent.
func (s *Store) RecentLatestScheduleEvents(since time.Time) (map[uint]InstanceEvent, error) {
	out := map[uint]InstanceEvent{}
	first, ok, err := s.ResidencyWindowStart(since)
	if err != nil || !ok {
		return out, err
	}
	var events []InstanceEvent
	if err := recentScheduleEventsQuery(s.db, first).Find(&events).Error; err != nil {
		return nil, err
	}
	for _, ev := range events {
		out[ev.DeploymentID] = ev
	}
	return out, nil
}

func recentScheduleEventsQuery(db *gorm.DB, firstID uint) *gorm.DB {
	db = acrossTenants(db).db
	latest := db.Model(&InstanceEvent{}).Select("MAX(id)").
		Where("kind = ? AND deployment_id <> 0 AND id >= ?", EventKindSchedule, firstID).Group("deployment_id")
	return db.Where("id IN (?)", latest)
}

// NodesWithoutRuntime is those of nodeIDs whose agent reports that the
// runtime it was told to use never came up (proto.RuntimeUnavailable, ADR
// 0097), with their identity and the code, in one query however many nodes
// are asked about.
func (s *Store) NodesWithoutRuntime(nodeIDs []uint) ([]Node, error) {
	if len(nodeIDs) == 0 {
		return nil, nil
	}
	var nodes []Node
	err := s.reader().Select(append(append([]string(nil), nodeIdentityColumns...), "runtime_driver", "runtime_gpu_blocked")).
		Where("id IN ? AND runtime_gpu_blocked IN ?", nodeIDs, proto.RuntimeUnavailableCodes()).
		Find(&nodes).Error
	return nodes, err
}
