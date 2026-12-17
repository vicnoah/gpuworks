package api

import (
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

const (
	// kubeConflictTTL exceeds kubelet's 5-minute maximum CrashLoopBackOff delay
	// so a crashing DaemonSet pod refreshes its conflict before expiry, while
	// resolved or uninstalled nodes clear automatically even without enrolling.
	kubeConflictTTL = 10 * time.Minute

	// kubeConflictMaxPerCluster caps the number of distinct node names kept in
	// memory per cluster entry so a leaked enrollment token cannot grow server
	// memory without bound.
	kubeConflictMaxPerCluster = 64

	kubeConflictMaxNodeNameLen = 253
)

// kubeConflictTracker keeps recent per-cluster node startup and enrollment
// conflicts in memory only (no database table): crashing agent pods re-report
// on restart, so state recovers automatically after a server restart and
// expires after kubeConflictTTL once resolved.
type kubeConflictTracker struct {
	mu            sync.Mutex
	ttl           time.Duration
	maxPerCluster int
	now           func() time.Time
	byCluster     map[uint]map[string]dto.KubeNodeConflict
}

func newKubeConflictTracker(now func() time.Time) *kubeConflictTracker {
	if now == nil {
		now = time.Now
	}
	return &kubeConflictTracker{
		ttl:           kubeConflictTTL,
		maxPerCluster: kubeConflictMaxPerCluster,
		now:           now,
		byCluster:     make(map[uint]map[string]dto.KubeNodeConflict),
	}
}

func (t *kubeConflictTracker) currentTime() time.Time {
	if t == nil || t.now == nil {
		return time.Now().UTC()
	}
	return t.now().UTC()
}

func (t *kubeConflictTracker) pruneClusterLocked(clusterID uint, now time.Time) map[string]dto.KubeNodeConflict {
	nodes := t.byCluster[clusterID]
	if len(nodes) == 0 {
		return nil
	}
	for name, c := range nodes {
		if now.Sub(c.ReportedAt) > t.ttl {
			delete(nodes, name)
		}
	}
	if len(nodes) == 0 {
		delete(t.byCluster, clusterID)
		return nil
	}
	return nodes
}

// Record stores or refreshes one node's conflict on clusterID. Repeated pod
// restarts for the same node update the entry in place instead of duplicating.
func (t *kubeConflictTracker) Record(clusterID uint, nodeName, reason, conflictingEntry string) {
	if t == nil || clusterID == 0 {
		return
	}
	nodeName = strings.TrimSpace(nodeName)
	if !validKubeConflictNodeName(nodeName) {
		return
	}
	now := t.currentTime()
	t.mu.Lock()
	defer t.mu.Unlock()

	nodes := t.pruneClusterLocked(clusterID, now)
	if nodes == nil {
		nodes = make(map[string]dto.KubeNodeConflict)
		t.byCluster[clusterID] = nodes
	}
	if _, exists := nodes[nodeName]; !exists && len(nodes) >= t.maxPerCluster {
		// Evict the oldest entry so the per-cluster bound always holds.
		var oldestName string
		var oldestAt time.Time
		for name, c := range nodes {
			if oldestName == "" || c.ReportedAt.Before(oldestAt) {
				oldestName = name
				oldestAt = c.ReportedAt
			}
		}
		if oldestName != "" {
			delete(nodes, oldestName)
		}
	}
	remediation := ""
	if reason == dto.KubeConflictHostAgentConf || reason == dto.KubeConflictStateDirLocked {
		remediation = dto.KubeRemediationHostUninstall
	}
	nodes[nodeName] = dto.KubeNodeConflict{
		NodeName:           nodeName,
		Reason:             reason,
		ConflictingEntry:   strings.TrimSpace(conflictingEntry),
		RemediationCommand: remediation,
		ReportedAt:         now,
	}
}

// ClearNode removes a node's active conflict once it enrolls cleanly.
func (t *kubeConflictTracker) ClearNode(clusterID uint, nodeName string) {
	if t == nil || clusterID == 0 {
		return
	}
	nodeName = strings.TrimSpace(nodeName)
	if nodeName == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if nodes := t.byCluster[clusterID]; nodes != nil {
		delete(nodes, nodeName)
		if len(nodes) == 0 {
			delete(t.byCluster, clusterID)
		}
	}
}

// ClearCluster removes every conflict for a revoked or deleted cluster entry.
func (t *kubeConflictTracker) ClearCluster(clusterID uint) {
	if t == nil || clusterID == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.byCluster, clusterID)
}

// List returns active conflicts for clusterID sorted deterministically by node name.
func (t *kubeConflictTracker) List(clusterID uint) []dto.KubeNodeConflict {
	if t == nil || clusterID == 0 {
		return nil
	}
	now := t.currentTime()
	t.mu.Lock()
	defer t.mu.Unlock()
	nodes := t.pruneClusterLocked(clusterID, now)
	if len(nodes) == 0 {
		return nil
	}
	out := make([]dto.KubeNodeConflict, 0, len(nodes))
	for _, c := range nodes {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NodeName < out[j].NodeName })
	return out
}

// NodeNamesByCluster returns active conflicting node names grouped by cluster ID.
func (t *kubeConflictTracker) NodeNamesByCluster() map[uint]map[string]bool {
	if t == nil {
		return nil
	}
	now := t.currentTime()
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[uint]map[string]bool, len(t.byCluster))
	for clusterID := range t.byCluster {
		if nodes := t.pruneClusterLocked(clusterID, now); len(nodes) > 0 {
			set := make(map[string]bool, len(nodes))
			for name := range nodes {
				set[name] = true
			}
			out[clusterID] = set
		}
	}
	return out
}

// mergedKubeConflicts combines in-memory startup/enrollment conflicts with
// cross-source GPU serial conflicts detected during inventory reporting.
func (a *apiHandlers) mergedKubeConflicts(clusterID uint) []dto.KubeNodeConflict {
	byNode := make(map[string]dto.KubeNodeConflict)
	for _, c := range a.kubeConflicts.List(clusterID) {
		byNode[c.NodeName] = c
	}
	if a.d.Store != nil {
		for _, gc := range a.d.Store.KubeGPUConflicts(clusterID) {
			if _, exists := byNode[gc.KubeNodeName]; !exists {
				cmd := ""
				if gc.ConflictingIsHost {
					cmd = dto.KubeRemediationHostUninstall
				}
				byNode[gc.KubeNodeName] = dto.KubeNodeConflict{
					NodeName:           gc.KubeNodeName,
					Reason:             dto.KubeConflictGPUSerial,
					RemediationCommand: cmd,
					ReportedAt:         gc.ReportedAt.UTC(),
				}
			}
		}
	}
	if len(byNode) == 0 {
		return nil
	}
	out := make([]dto.KubeNodeConflict, 0, len(byNode))
	for _, c := range byNode {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NodeName < out[j].NodeName })
	return out
}

// mergedKubeConflictCounts counts unique conflicting nodes per cluster ID across
// startup/enrollment conflicts and cross-source GPU serial conflicts.
func (a *apiHandlers) mergedKubeConflictCounts() map[uint]int {
	sets := a.kubeConflicts.NodeNamesByCluster()
	if sets == nil {
		sets = make(map[uint]map[string]bool)
	}
	if a.d.Store != nil {
		for clusterID, names := range a.d.Store.KubeGPUConflictNodes() {
			set := sets[clusterID]
			if set == nil {
				set = make(map[string]bool, len(names))
				sets[clusterID] = set
			}
			for name := range names {
				set[name] = true
			}
		}
	}
	out := make(map[uint]int, len(sets))
	for clusterID, set := range sets {
		out[clusterID] = len(set)
	}
	return out
}

func validKubeConflictNodeName(name string) bool {
	if len(name) == 0 || len(name) > kubeConflictMaxNodeNameLen {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '.' && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func validAgentKubeConflictReason(reason string) bool {
	switch reason {
	case dto.KubeConflictHostAgentConf, dto.KubeConflictStateDirLocked:
		return true
	default:
		return false
	}
}

// kubeReportConflict records a lightweight startup conflict reported by a
// Kubernetes DaemonSet agent before it exits on a host-agent conflict. It
// authenticates with the cluster's enrollment token, accepts only closed enum
// reasons, stores no free-form client text, and creates no node record.
func (a *apiHandlers) kubeReportConflict(w http.ResponseWriter, r *http.Request) {
	var req dto.KubeConflictReportRequest
	if !decodeJSONBodyAs(w, r, &req, jsonBody{Limit: 2048, FromAgent: true}) {
		return
	}
	req.Token = strings.TrimSpace(req.Token)
	req.NodeName = strings.TrimSpace(req.NodeName)
	req.Reason = strings.TrimSpace(req.Reason)
	if req.Token == "" {
		writeProductError(w, http.StatusBadRequest, ErrorFieldInvalid, "token is required", map[string]any{"field": "token", "detail": "token is required"})
		return
	}
	if !validKubeConflictNodeName(req.NodeName) {
		writeProductError(w, http.StatusBadRequest, ErrorFieldInvalid, "node_name is invalid", map[string]any{"field": "node_name", "detail": "node_name is invalid"})
		return
	}
	if !validAgentKubeConflictReason(req.Reason) {
		writeProductError(w, http.StatusBadRequest, ErrorFieldInvalid, "reason is unsupported", map[string]any{"field": "reason", "detail": "reason is unsupported"})
		return
	}
	cluster, err := a.d.Store.KubeClusterByToken(req.Token)
	if err != nil {
		if errors.Is(err, store.ErrKubeTokenUnknown) {
			writeProductError(w, http.StatusForbidden, ErrorKubeEnrollRefused, err.Error(), map[string]any{"reason": "unknown_token"})
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	a.kubeConflicts.Record(cluster.ID, req.NodeName, req.Reason, "")
	if a.d.Log != nil {
		a.d.Log.Warn("kubernetes node startup conflict reported", "cluster", cluster.Name, "node", req.NodeName, "reason", req.Reason)
	}
	w.WriteHeader(http.StatusNoContent)
}
