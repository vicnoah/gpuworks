package store

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/accelerator"
	"gpuworks.ai/gpuworks/internal/proto"
)

const crossSourceConflictTTL = 10 * time.Minute

// CrossSourceGPUConflict records that a node from one onboarding source (for
// example, a Kubernetes cluster DaemonSet using a custom StateDir) reported
// GPU hardware serials already claimed by a node from a different source (such
// as a standalone host agent or another cluster). Deleting the incumbent node
// clears its DB claim so the newcomer can adopt the GPUs on its next report.
type CrossSourceGPUConflict struct {
	NodeID              uint
	NodeUUID            string
	KubeClusterID       uint
	KubeNodeName        string
	ConflictingNodeUUID string
	ConflictingNodeName string
	// ConflictingIsHost is true when the incumbent holder is a standalone host
	// node (neither Kubernetes nor Slurm), so the server can suggest host
	// agent uninstallation.
	ConflictingIsHost bool
	GPUUUIDs          []string
	ReportedAt        time.Time
}

type crossSourceCleanSnap struct {
	sig string
	gen uint64
}

type crossSourceConflictTracker struct {
	mu          sync.Mutex
	topologyGen uint64
	byNode      map[uint]CrossSourceGPUConflict
	cleanByNode map[uint]crossSourceCleanSnap
}

func (t *crossSourceConflictTracker) genLocked() uint64 {
	if t.topologyGen == 0 {
		t.topologyGen = 1
	}
	return t.topologyGen
}

func crossSourceConflictEqual(a, b CrossSourceGPUConflict) bool {
	return a.NodeID == b.NodeID &&
		a.NodeUUID == b.NodeUUID &&
		a.KubeClusterID == b.KubeClusterID &&
		a.KubeNodeName == b.KubeNodeName &&
		a.ConflictingNodeUUID == b.ConflictingNodeUUID &&
		a.ConflictingNodeName == b.ConflictingNodeName &&
		a.ConflictingIsHost == b.ConflictingIsHost &&
		slices.Equal(a.GPUUUIDs, b.GPUUUIDs)
}

func (t *crossSourceConflictTracker) canSkip(nodeID uint, sig string) (bool, uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	gen := t.genLocked()
	if nodeID == 0 {
		return false, gen
	}
	if _, active := t.byNode[nodeID]; active {
		return false, gen
	}
	snap, ok := t.cleanByNode[nodeID]
	return ok && snap.sig == sig && snap.gen == gen, gen
}

func (t *crossSourceConflictTracker) recordClean(nodeID uint, sig string, checkedAtGen uint64) {
	if nodeID == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	_, wasConflicting := t.byNode[nodeID]
	delete(t.byNode, nodeID)
	curGen := t.genLocked()
	if checkedAtGen != 0 && curGen != checkedAtGen {
		if wasConflicting {
			t.topologyGen = curGen + 1
		}
		delete(t.cleanByNode, nodeID)
		return
	}
	if t.cleanByNode == nil {
		t.cleanByNode = make(map[uint]crossSourceCleanSnap)
	}
	if wasConflicting {
		curGen++
		t.topologyGen = curGen
	} else if prev, ok := t.cleanByNode[nodeID]; !ok || prev.sig != sig {
		curGen++
		t.topologyGen = curGen
	}
	t.cleanByNode[nodeID] = crossSourceCleanSnap{sig: sig, gen: curGen}
}

func (t *crossSourceConflictTracker) set(c CrossSourceGPUConflict) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.byNode == nil {
		t.byNode = make(map[uint]CrossSourceGPUConflict)
	}
	prev, existed := t.byNode[c.NodeID]
	t.byNode[c.NodeID] = c
	_, hadClean := t.cleanByNode[c.NodeID]
	delete(t.cleanByNode, c.NodeID)
	if !existed || hadClean || !crossSourceConflictEqual(prev, c) {
		t.topologyGen = t.genLocked() + 1
	}
}

func (t *crossSourceConflictTracker) clearNode(nodeID uint) {
	if nodeID == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.byNode, nodeID)
	delete(t.cleanByNode, nodeID)
	t.topologyGen = t.genLocked() + 1
}

func (t *crossSourceConflictTracker) clearCluster(clusterID uint) {
	if clusterID == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, c := range t.byNode {
		if c.KubeClusterID == clusterID {
			delete(t.byNode, id)
		}
	}
	t.topologyGen = t.genLocked() + 1
}

func (t *crossSourceConflictTracker) bumpTopology() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.topologyGen = t.genLocked() + 1
}

func (t *crossSourceConflictTracker) pruneLocked(now time.Time) {
	for id, c := range t.byNode {
		if now.Sub(c.ReportedAt) > crossSourceConflictTTL {
			delete(t.byNode, id)
		}
	}
}

func (t *crossSourceConflictTracker) kubeByCluster(clusterID uint) []CrossSourceGPUConflict {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(time.Now().UTC())
	var out []CrossSourceGPUConflict
	for _, c := range t.byNode {
		if c.KubeClusterID == clusterID && c.KubeNodeName != "" {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].KubeNodeName < out[j].KubeNodeName })
	return out
}

func (t *crossSourceConflictTracker) kubeCounts() map[uint]map[string]bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(time.Now().UTC())
	if len(t.byNode) == 0 {
		return nil
	}
	out := make(map[uint]map[string]bool)
	for _, c := range t.byNode {
		if c.KubeClusterID == 0 || c.KubeNodeName == "" {
			continue
		}
		set := out[c.KubeClusterID]
		if set == nil {
			set = make(map[string]bool)
			out[c.KubeClusterID] = set
		}
		set[c.KubeNodeName] = true
	}
	return out
}

// KubeGPUConflicts returns active cross-source GPU serial conflicts detected
// during inventory reporting for the given Kubernetes cluster entry.
func (s *Store) KubeGPUConflicts(clusterID uint) []CrossSourceGPUConflict {
	if s == nil || s.storeState == nil || clusterID == 0 {
		return nil
	}
	return s.crossSourceConflicts.kubeByCluster(clusterID)
}

// KubeGPUConflictNodes returns the conflicting node names per Kubernetes
// cluster ID so the API can merge them cleanly without double-counting.
func (s *Store) KubeGPUConflictNodes() map[uint]map[string]bool {
	if s == nil || s.storeState == nil {
		return nil
	}
	return s.crossSourceConflicts.kubeCounts()
}

func (s *Store) canSkipCrossSourceCheck(nodeID uint, sig string) (bool, uint64) {
	if s == nil || s.storeState == nil {
		return false, 0
	}
	return s.crossSourceConflicts.canSkip(nodeID, sig)
}

func (s *Store) recordCrossSourceClean(nodeID uint, sig string, checkedAtGen uint64) {
	if s == nil || s.storeState == nil {
		return
	}
	s.crossSourceConflicts.recordClean(nodeID, sig, checkedAtGen)
}

func (s *Store) setCrossSourceConflict(c CrossSourceGPUConflict) {
	if s == nil || s.storeState == nil {
		return
	}
	s.crossSourceConflicts.set(c)
}

func (s *Store) clearCrossSourceConflictNode(nodeID uint) {
	if s == nil || s.storeState == nil {
		return
	}
	s.crossSourceConflicts.clearNode(nodeID)
}

func (s *Store) clearCrossSourceConflictCluster(clusterID uint) {
	if s == nil || s.storeState == nil {
		return
	}
	s.crossSourceConflicts.clearCluster(clusterID)
}

func (s *Store) bumpCrossSourceTopology() {
	if s == nil || s.storeState == nil {
		return
	}
	s.crossSourceConflicts.bumpTopology()
}

func nodeSourceKey(kubeClusterID, slurmClusterID uint) string {
	switch {
	case kubeClusterID > 0:
		return fmt.Sprintf("kube:%d", kubeClusterID)
	case slurmClusterID > 0:
		return fmt.Sprintf("slurm:%d", slurmClusterID)
	default:
		return "host"
	}
}

// crossSourceSignature summarizes the inputs that affect cross-source GPU
// ownership for one node so steady-state status reports with unchanged host
// identity and usable card roster skip extra DB queries completely.
func crossSourceSignature(hostSystemUUID string, cards []proto.GPUInfo) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(hostSystemUUID))
	for _, card := range cards {
		if !accelerator.CardUsable(card.Ownership) {
			continue
		}
		b.WriteByte('|')
		b.WriteString(card.UUID)
	}
	return b.String()
}

type nodeBusyCards struct {
	idents  map[string]bool
	indexes map[int]bool
}

func (b nodeBusyCards) has(ident string, index int) bool {
	return b.idents[ident] || b.indexes[index]
}

func loadNodeBusyCardsTx(tx *gorm.DB, nodeID uint) (nodeBusyCards, error) {
	var rows []Instance
	if err := liveInstancesQuery(tx).
		Select("GPUIdents", "GPUIndexes").
		Where("node_id = ?", nodeID).
		Find(&rows).Error; err != nil {
		return nodeBusyCards{}, err
	}
	out := nodeBusyCards{
		idents:  make(map[string]bool),
		indexes: make(map[int]bool),
	}
	for _, r := range rows {
		if strings.TrimSpace(r.GPUIdents) != "" {
			var idents []string
			if err := json.Unmarshal([]byte(r.GPUIdents), &idents); err == nil && len(idents) > 0 {
				for _, id := range idents {
					out.idents[id] = true
				}
				continue
			}
		}
		if strings.TrimSpace(r.GPUIndexes) != "" {
			var indexes []int
			if err := json.Unmarshal([]byte(r.GPUIndexes), &indexes); err == nil {
				for _, idx := range indexes {
					out.indexes[idx] = true
				}
			}
		}
	}
	return out, nil
}

// crossSourceGPUConflictTx checks whether self is attempting to claim physical
// GPUs already owned by a node from a different onboarding source, and filters
// out only the conflicting cards (leaving non-conflicting cards and GPUProbeOK
// intact).
//
// Incumbency is decided by who already holds the card in the gpus table, not
// by row creation order alone: a pending manual node created earlier (with no
// GPUs yet) cannot evict an active Kubernetes node that already claimed the
// card. When both nodes already hold the same card (legacy overlap present
// before upgrade), the lower node ID wins deterministically; if the higher-ID
// node currently runs live instances on that conflicting card, the card is
// retained so upgrading never drops busy workloads while the conflict is still
// surfaced to the operator.
func crossSourceGPUConflictTx(tx *gorm.DB, self Node, cards []proto.GPUInfo, now time.Time) ([]proto.GPUInfo, *CrossSourceGPUConflict, error) {
	selfSource := nodeSourceKey(self.KubeClusterID, self.SlurmClusterID)
	var serials []string
	seenSerial := make(map[string]bool)
	usableCount := 0
	for _, card := range cards {
		if !accelerator.CardUsable(card.Ownership) {
			continue
		}
		usableCount++
		if serial, ok := accelerator.CardSerial(card.UUID); ok && serial != "" && !seenSerial[serial] {
			seenSerial[serial] = true
			serials = append(serials, serial)
		}
	}
	if usableCount == 0 {
		return cards, nil, nil
	}

	var conflict *CrossSourceGPUConflict
	conflictingSerials := make(map[string]bool)
	selfHeldConflicting := make(map[string]bool)
	slotConflict := false
	selfHeldSlotConflict := false

	if len(serials) > 0 {
		// Check which of these serials self already holds in the gpus table.
		var selfHeldUUIDs []string
		if err := tx.Table("gpus").
			Select("uuid").
			Where("node_id = ? AND ownership = '' AND uuid IN ?", self.ID, serials).
			Pluck("uuid", &selfHeldUUIDs).Error; err != nil {
			return nil, nil, err
		}
		selfHeld := make(map[string]bool, len(selfHeldUUIDs))
		for _, u := range selfHeldUUIDs {
			selfHeld[u] = true
		}

		type holderRow struct {
			NodeID         uint
			NodeUUID       string
			NodeName       string
			KubeClusterID  uint
			SlurmClusterID uint
			GPUUUID        string
		}
		var rows []holderRow
		if err := tx.Table("gpus").
			Select("nodes.id AS node_id, nodes.uuid AS node_uuid, nodes.name AS node_name, nodes.kube_cluster_id, nodes.slurm_cluster_id, gpus.uuid AS gpu_uuid").
			Joins("JOIN nodes ON nodes.id = gpus.node_id").
			Where("gpus.ownership = '' AND gpus.uuid IN ? AND nodes.id <> ?", serials, self.ID).
			Order("nodes.id ASC, gpus.uuid ASC").
			Scan(&rows).Error; err != nil {
			return nil, nil, err
		}
		for _, r := range rows {
			if nodeSourceKey(r.KubeClusterID, r.SlurmClusterID) == selfSource {
				continue
			}
			// If self already holds this card too (legacy dual-claim), keep the
			// earlier node ID as incumbent so both nodes do not flap.
			if selfHeld[r.GPUUUID] && r.NodeID > self.ID {
				continue
			}
			if conflictingSerials[r.GPUUUID] {
				continue
			}
			conflictingSerials[r.GPUUUID] = true
			if selfHeld[r.GPUUUID] {
				selfHeldConflicting[r.GPUUUID] = true
			}
			if conflict == nil {
				conflict = &CrossSourceGPUConflict{
					NodeID:              self.ID,
					NodeUUID:            self.UUID,
					KubeClusterID:       self.KubeClusterID,
					KubeNodeName:        self.KubeNodeName,
					ConflictingNodeUUID: r.NodeUUID,
					ConflictingNodeName: r.NodeName,
					ConflictingIsHost:   r.KubeClusterID == 0 && r.SlurmClusterID == 0,
					ReportedAt:          now,
				}
			}
			conflict.GPUUUIDs = append(conflict.GPUUUIDs, r.GPUUUID)
		}
	}

	// Auxiliary HostSystemUUID check for cards without hardware serials (e.g.
	// slot-based IDs): uses idx_nodes_host_system_uuid and only triggers across
	// different onboarding sources so multiple logical nodes from the same
	// source on one host remain allowed.
	hostUUID := strings.TrimSpace(self.HostSystemUUID)
	if conflict == nil && len(serials) == 0 && hostUUID != "" {
		type hostRow struct {
			NodeID         uint
			NodeUUID       string
			NodeName       string
			KubeClusterID  uint
			SlurmClusterID uint
		}
		var rows []hostRow
		if err := tx.Table("nodes").
			Select("id AS node_id, uuid AS node_uuid, name AS node_name, kube_cluster_id, slurm_cluster_id").
			Where("host_system_uuid = ? AND gpu_count > 0 AND id <> ?", hostUUID, self.ID).
			Order("id ASC").
			Scan(&rows).Error; err != nil {
			return nil, nil, err
		}
		for _, r := range rows {
			if nodeSourceKey(r.KubeClusterID, r.SlurmClusterID) == selfSource {
				continue
			}
			if self.GPUCount > 0 && r.NodeID > self.ID {
				continue
			}
			slotConflict = true
			selfHeldSlotConflict = self.GPUCount > 0
			conflict = &CrossSourceGPUConflict{
				NodeID:              self.ID,
				NodeUUID:            self.UUID,
				KubeClusterID:       self.KubeClusterID,
				KubeNodeName:        self.KubeNodeName,
				ConflictingNodeUUID: r.NodeUUID,
				ConflictingNodeName: r.NodeName,
				ConflictingIsHost:   r.KubeClusterID == 0 && r.SlurmClusterID == 0,
				ReportedAt:          now,
			}
			break
		}
	}

	if conflict == nil {
		return cards, nil, nil
	}

	var busy nodeBusyCards
	var idents map[int]string
	if len(selfHeldConflicting) > 0 || selfHeldSlotConflict {
		var err error
		busy, err = loadNodeBusyCardsTx(tx, self.ID)
		if err != nil {
			return nil, nil, err
		}
		idents = reportedCardIdents(cards)
	}

	filtered := make([]proto.GPUInfo, 0, len(cards))
	for _, card := range cards {
		if !accelerator.CardUsable(card.Ownership) {
			filtered = append(filtered, card)
			continue
		}
		if slotConflict {
			if selfHeldSlotConflict && busy.has(idents[card.Index], card.Index) {
				filtered = append(filtered, card)
			}
			continue
		}
		if serial, ok := accelerator.CardSerial(card.UUID); ok && conflictingSerials[serial] {
			if selfHeldConflicting[serial] && busy.has(idents[card.Index], card.Index) {
				filtered = append(filtered, card)
			}
			continue
		}
		filtered = append(filtered, card)
	}
	return filtered, conflict, nil
}
