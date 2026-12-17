package store

import (
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/accelerator"
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

func TestCrossSourceGPUSerialConflictAndRecoveryAfterDelete(t *testing.T) {
	s, err := Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	// 1. Standalone host node claims GPU serial GPU-aaaa-1111.
	hostNode, _, err := s.CreateNodePending("host-1", "agent_dial")
	if err != nil {
		t.Fatal(err)
	}
	const gpuSerial = "GPU-aaaa1111-bbbb-cccc-dddd-eeeeeeeeeeee"
	ok := true
	if err := s.UpdateNodeStatus(hostNode.UUID, proto.NodeStatus{
		GPUProbeOK: &ok,
		Sys:        proto.SysInfo{Hostname: "gpu-host-1", RuntimeDriver: "docker"},
		GPUs:       []proto.GPUInfo{{Index: 0, UUID: gpuSerial, Name: "NVIDIA H100", Vendor: "nvidia", MemoryTotalBytes: 80 * 1024 * 1024 * 1024, Healthy: true}},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. A second logical standalone node on the SAME host with a DIFFERENT card
	//    and the same HostSystemUUID must NOT conflict (same source, distinct card).
	hostNode2, _, err := s.CreateNodePending("host-2", "agent_dial")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.SetNodeHostSystemUUID(hostNode.UUID, "11111111-2222-3333-4444-555555555555")
	_, _ = s.SetNodeHostSystemUUID(hostNode2.UUID, "11111111-2222-3333-4444-555555555555")
	if err := s.UpdateNodeStatus(hostNode2.UUID, proto.NodeStatus{
		GPUProbeOK: &ok,
		Sys:        proto.SysInfo{Hostname: "gpu-host-1", RuntimeDriver: "docker"},
		GPUs:       []proto.GPUInfo{{Index: 1, UUID: "GPU-bbbb2222-bbbb-cccc-dddd-eeeeeeeeeeee", Name: "NVIDIA H100", Vendor: "nvidia", MemoryTotalBytes: 80 * 1024 * 1024 * 1024, Healthy: true}},
	}); err != nil {
		t.Fatal(err)
	}
	n2, err := s.NodeByUUID(hostNode2.UUID)
	if err != nil || n2.GPUCount != 1 {
		t.Fatalf("second logical standalone node should adopt its distinct GPU: node=%+v err=%v", n2, err)
	}

	// 3. A Kubernetes cluster DaemonSet node (bypassing /opt/gpuworks with a custom StateDir)
	//    reports the same physical GPU serial -> conflict detected, GPUs NOT adopted.
	cluster, err := s.CreateKubeCluster(KubeCluster{Name: "k8s-custom-dir"})
	if err != nil {
		t.Fatal(err)
	}
	kubeNode, _, err := s.EnrollKubeNode(cluster.Token, "uid-custom", "k8s-gpu-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateNodeStatus(kubeNode.UUID, proto.NodeStatus{
		GPUProbeOK: &ok,
		Sys:        proto.SysInfo{Hostname: "gpu-host-1", RuntimeDriver: "kube"},
		GPUs:       []proto.GPUInfo{{Index: 0, UUID: gpuSerial, Name: "NVIDIA H100", Vendor: "nvidia", MemoryTotalBytes: 80 * 1024 * 1024 * 1024, Healthy: true}},
	}); err != nil {
		t.Fatal(err)
	}
	kn, err := s.NodeByUUID(kubeNode.UUID)
	if err != nil {
		t.Fatal(err)
	}
	if kn.GPUCount != 0 || len(kn.GPUs) != 0 {
		t.Fatalf("conflicting kube node must not adopt already-claimed GPU: gpu_count=%d gpus=%d", kn.GPUCount, len(kn.GPUs))
	}
	conflicts := s.KubeGPUConflicts(cluster.ID)
	if len(conflicts) != 1 || conflicts[0].KubeNodeName != "k8s-gpu-1" || conflicts[0].ConflictingNodeUUID != hostNode.UUID {
		t.Fatalf("KubeGPUConflicts = %+v, want k8s-gpu-1 conflicting with %s", conflicts, hostNode.UUID)
	}

	// Incumbent host node remains intact.
	hn, err := s.NodeByUUID(hostNode.UUID)
	if err != nil || hn.GPUCount != 1 {
		t.Fatalf("incumbent host node was disturbed: node=%+v err=%v", hn, err)
	}

	// 4. Deleting the old standalone node clears its GPU claim; the K8s node's next
	//    status report adopts the GPU cleanly and clears the conflict.
	if err := s.DeleteNode(hostNode.UUID); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateNodeStatus(kubeNode.UUID, proto.NodeStatus{
		GPUProbeOK: &ok,
		Sys:        proto.SysInfo{Hostname: "gpu-host-1", RuntimeDriver: "kube"},
		GPUs:       []proto.GPUInfo{{Index: 0, UUID: gpuSerial, Name: "NVIDIA H100", Vendor: "nvidia", MemoryTotalBytes: 80 * 1024 * 1024 * 1024, Healthy: true}},
	}); err != nil {
		t.Fatal(err)
	}
	knAfter, err := s.NodeByUUID(kubeNode.UUID)
	if err != nil || knAfter.GPUCount != 1 {
		t.Fatalf("kube node should adopt GPU after old node deleted: node=%+v err=%v", knAfter, err)
	}
	if conflicts := s.KubeGPUConflicts(cluster.ID); len(conflicts) != 0 {
		t.Fatalf("KubeGPUConflicts after recovery = %+v, want empty", conflicts)
	}
}

func TestCrossSourceHostSystemUUIDAuxiliaryConflictForSlotIDs(t *testing.T) {
	s, err := Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	hostNode, _, err := s.CreateNodePending("ascend-host", "agent_dial")
	if err != nil {
		t.Fatal(err)
	}
	const hostUUID = "aaaaaaaa-1111-2222-3333-444444444444"
	_, _ = s.SetNodeHostSystemUUID(hostNode.UUID, hostUUID)
	ok := true
	if err := s.UpdateNodeStatus(hostNode.UUID, proto.NodeStatus{
		GPUProbeOK: &ok,
		Sys:        proto.SysInfo{Hostname: "ascend-1", RuntimeDriver: "docker"},
		GPUs:       []proto.GPUInfo{{Index: 0, UUID: "ascend-0", Name: "Ascend 910B", Vendor: "ascend", MemoryTotalBytes: 64 * 1024 * 1024 * 1024, Healthy: true}},
	}); err != nil {
		t.Fatal(err)
	}

	cluster, err := s.CreateKubeCluster(KubeCluster{Name: "k8s-ascend"})
	if err != nil {
		t.Fatal(err)
	}
	kubeNode, _, err := s.EnrollKubeNode(cluster.Token, "uid-ascend", "k8s-ascend-1")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.SetNodeHostSystemUUID(kubeNode.UUID, hostUUID)
	if err := s.UpdateNodeStatus(kubeNode.UUID, proto.NodeStatus{
		GPUProbeOK: &ok,
		Sys:        proto.SysInfo{Hostname: "ascend-1", RuntimeDriver: "kube"},
		GPUs:       []proto.GPUInfo{{Index: 0, UUID: "ascend-0", Name: "Ascend 910B", Vendor: "ascend", MemoryTotalBytes: 64 * 1024 * 1024 * 1024, Healthy: true}},
	}); err != nil {
		t.Fatal(err)
	}
	kn, err := s.NodeByUUID(kubeNode.UUID)
	if err != nil || kn.GPUCount != 0 {
		t.Fatalf("slot-ID node sharing HostSystemUUID across sources must be blocked: node=%+v err=%v", kn, err)
	}
	if conflicts := s.KubeGPUConflicts(cluster.ID); len(conflicts) != 1 || conflicts[0].KubeNodeName != "k8s-ascend-1" {
		t.Fatalf("KubeGPUConflicts = %+v, want k8s-ascend-1", conflicts)
	}
}

func TestCrossSourcePendingEarlierNodeCannotEvictActiveHolder(t *testing.T) {
	s, err := Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	// Earlier pending manual node (ID=1) has NOT installed or claimed GPUs yet.
	pendingHost, _, err := s.CreateNodePending("pending-host", "agent_dial")
	if err != nil {
		t.Fatal(err)
	}
	// Later K8s node (ID=2) enrolls and actively claims GPU-active.
	cluster, err := s.CreateKubeCluster(KubeCluster{Name: "k8s-active"})
	if err != nil {
		t.Fatal(err)
	}
	kubeNode, _, err := s.EnrollKubeNode(cluster.Token, "uid-active", "k8s-gpu-active")
	if err != nil {
		t.Fatal(err)
	}
	const gpuSerial = "GPU-99999999-2222-3333-4444-555555555555"
	ok := true
	if err := s.UpdateNodeStatus(kubeNode.UUID, proto.NodeStatus{
		GPUProbeOK: &ok,
		Sys:        proto.SysInfo{Hostname: "gpu-host-active", RuntimeDriver: "kube"},
		GPUs:       []proto.GPUInfo{{Index: 0, UUID: gpuSerial, Name: "NVIDIA H100", Vendor: "nvidia", MemoryTotalBytes: 80 * 1024 * 1024 * 1024, Healthy: true}},
	}); err != nil {
		t.Fatal(err)
	}

	// Now the older pending manual node (ID=1) mistakenly installs and reports the same GPU.
	// Because kubeNode already holds the GPU in the gpus table, pendingHost must be refused
	// and kubeNode must keep its GPU on subsequent heartbeats.
	if err := s.UpdateNodeStatus(pendingHost.UUID, proto.NodeStatus{
		GPUProbeOK: &ok,
		Sys:        proto.SysInfo{Hostname: "gpu-host-active", RuntimeDriver: "docker"},
		GPUs:       []proto.GPUInfo{{Index: 0, UUID: gpuSerial, Name: "NVIDIA H100", Vendor: "nvidia", MemoryTotalBytes: 80 * 1024 * 1024 * 1024, Healthy: true}},
	}); err != nil {
		t.Fatal(err)
	}
	ph, err := s.NodeByUUID(pendingHost.UUID)
	if err != nil || ph.GPUCount != 0 {
		t.Fatalf("earlier pending host must not steal GPU from active kube holder: node=%+v err=%v", ph, err)
	}

	// Next heartbeat from kubeNode still keeps its GPU intact.
	if err := s.UpdateNodeStatus(kubeNode.UUID, proto.NodeStatus{
		GPUProbeOK: &ok,
		Sys:        proto.SysInfo{Hostname: "gpu-host-active", RuntimeDriver: "kube"},
		GPUs:       []proto.GPUInfo{{Index: 0, UUID: gpuSerial, Name: "NVIDIA H100", Vendor: "nvidia", MemoryTotalBytes: 80 * 1024 * 1024 * 1024, Healthy: true}},
	}); err != nil {
		t.Fatal(err)
	}
	kn, err := s.NodeByUUID(kubeNode.UUID)
	if err != nil || kn.GPUCount != 1 {
		t.Fatalf("active kube holder must keep its GPU on next report: node=%+v err=%v", kn, err)
	}
}

func TestCrossSourcePartialCardConflictKeepsNonConflictingCard(t *testing.T) {
	s, err := Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	hostNode, _, err := s.CreateNodePending("host-partial", "agent_dial")
	if err != nil {
		t.Fatal(err)
	}
	const card0 = "GPU-aaaaaaaa-0000-0000-0000-000000000000"
	const card1 = "GPU-bbbbbbbb-1111-1111-1111-111111111111"
	ok := true
	if err := s.UpdateNodeStatus(hostNode.UUID, proto.NodeStatus{
		GPUProbeOK: &ok,
		Sys:        proto.SysInfo{Hostname: "host-partial", RuntimeDriver: "docker"},
		GPUs: []proto.GPUInfo{
			{Index: 0, UUID: card0, Name: "NVIDIA H100", Vendor: "nvidia", MemoryTotalBytes: 80 << 30, Healthy: true},
		},
	}); err != nil {
		t.Fatal(err)
	}

	cluster, err := s.CreateKubeCluster(KubeCluster{Name: "ack-partial", ServerURL: "https://gw.example:8800"})
	if err != nil {
		t.Fatal(err)
	}
	kubeNode, _, err := s.EnrollKubeNode(cluster.Token, "uid-partial", "k8s-partial")
	if err != nil {
		t.Fatal(err)
	}
	// K8s node reports 2 cards: card0 conflicts with hostNode, card1 is free.
	// Only card0 must be dropped; card1 stays adopted and GPUProbeOK is preserved.
	if err := s.UpdateNodeStatus(kubeNode.UUID, proto.NodeStatus{
		GPUProbeOK: &ok,
		Sys:        proto.SysInfo{Hostname: "host-partial", RuntimeDriver: "kube"},
		GPUs: []proto.GPUInfo{
			{Index: 0, UUID: card0, Name: "NVIDIA H100", Vendor: "nvidia", MemoryTotalBytes: 80 << 30, Healthy: true},
			{Index: 1, UUID: card1, Name: "NVIDIA H100", Vendor: "nvidia", MemoryTotalBytes: 80 << 30, Healthy: true},
		},
	}); err != nil {
		t.Fatal(err)
	}

	kn, err := s.NodeByUUID(kubeNode.UUID)
	if err != nil {
		t.Fatal(err)
	}
	var gotGPUs []GPU
	if err := s.DB().Where("node_id = ?", kubeNode.ID).Find(&gotGPUs).Error; err != nil {
		t.Fatal(err)
	}
	if kn.GPUCount != 1 || len(gotGPUs) != 1 || gotGPUs[0].UUID != card1 {
		t.Fatalf("k8s node GPUs = %+v (count=%d), want only non-conflicting %s", gotGPUs, kn.GPUCount, card1)
	}
	conflicts := s.KubeGPUConflicts(cluster.ID)
	if len(conflicts) != 1 || len(conflicts[0].GPUUUIDs) != 1 || conflicts[0].GPUUUIDs[0] != card0 {
		t.Fatalf("conflicts = %+v, want conflict naming only %s", conflicts, card0)
	}
}

func TestCrossSourceLegacyDualClaimUpgradePreservesBusyCard(t *testing.T) {
	s, err := Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	hostNode, _, err := s.CreateNodePending("host-legacy", "agent_dial")
	if err != nil {
		t.Fatal(err)
	}
	cluster, err := s.CreateKubeCluster(KubeCluster{Name: "ack-legacy", ServerURL: "https://gw.example:8800"})
	if err != nil {
		t.Fatal(err)
	}
	kubeNode, _, err := s.EnrollKubeNode(cluster.Token, "uid-legacy", "k8s-legacy")
	if err != nil {
		t.Fatal(err)
	}
	const busyCard = "GPU-cccccccc-0000-0000-0000-000000000000"
	const idleCard = "GPU-dddddddd-1111-1111-1111-111111111111"

	// Simulate pre-upgrade legacy state where BOTH hostNode (lower ID) and
	// kubeNode (higher ID) already hold busyCard and idleCard in gpus.
	for _, nID := range []uint{hostNode.ID, kubeNode.ID} {
		for idx, u := range []string{busyCard, idleCard} {
			if err := s.DB().Create(&GPU{
				NodeID: nID, Index: idx, Ident: accelerator.CardIdent(u, ""), UUID: u, Name: "NVIDIA H100", Vendor: "nvidia",
			}).Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := s.DB().Model(&Node{}).Where("id = ?", nID).Update("gpu_count", 2).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Place a live instance on kubeNode's busyCard so upgrading must not drop it.
	dep := Deployment{
		TenantID: DefaultTenantID, OwnerAccountID: 1, Name: "dep-legacy", Engine: "vllm",
	}
	if err := s.DB().Create(&dep).Error; err != nil {
		t.Fatal(err)
	}
	inst := Instance{
		TenantID: DefaultTenantID, UUID: "inst-legacy-1", DeploymentID: dep.ID,
		NodeID: kubeNode.ID, State: proto.InstRunning,
		GPUIndexes: "[0]", GPUIdents: `["` + accelerator.CardIdent(busyCard, "") + `"]`,
	}
	if err := s.DB().Create(&inst).Error; err != nil {
		t.Fatal(err)
	}

	// First status report after upgrade on kubeNode (higher ID):
	// busyCard stays (running instance protected), idleCard is dropped, and conflict is surfaced.
	ok := true
	if err := s.UpdateNodeStatus(kubeNode.UUID, proto.NodeStatus{
		GPUProbeOK: &ok,
		Sys:        proto.SysInfo{Hostname: "host-legacy", RuntimeDriver: "kube"},
		GPUs: []proto.GPUInfo{
			{Index: 0, UUID: busyCard, Name: "NVIDIA H100", Vendor: "nvidia", MemoryTotalBytes: 80 << 30, Healthy: true},
			{Index: 1, UUID: idleCard, Name: "NVIDIA H100", Vendor: "nvidia", MemoryTotalBytes: 80 << 30, Healthy: true},
		},
	}); err != nil {
		t.Fatal(err)
	}

	kn, err := s.NodeByUUID(kubeNode.UUID)
	if err != nil {
		t.Fatal(err)
	}
	var gotGPUs []GPU
	if err := s.DB().Where("node_id = ?", kubeNode.ID).Find(&gotGPUs).Error; err != nil {
		t.Fatal(err)
	}
	if kn.GPUCount != 1 || len(gotGPUs) != 1 || gotGPUs[0].UUID != busyCard {
		t.Fatalf("after upgrade, kubeNode GPUs = %+v (count=%d), want busy %s preserved and idle %s dropped", gotGPUs, kn.GPUCount, busyCard, idleCard)
	}
	conflicts := s.KubeGPUConflicts(cluster.ID)
	if len(conflicts) != 1 || len(conflicts[0].GPUUUIDs) != 2 {
		t.Fatalf("conflicts = %+v, want conflict still surfacing both overlapping GPUs", conflicts)
	}
}

func TestNodeHostSystemUUIDIndexUsedByQueryPlan(t *testing.T) {
	s, err := Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	var plans []struct {
		Detail string `gorm:"column:detail"`
	}
	if err := s.DB().Raw(
		`EXPLAIN QUERY PLAN SELECT id, uuid, name, kube_cluster_id, slurm_cluster_id FROM nodes WHERE host_system_uuid = ? AND gpu_count > 0 AND id <> ? ORDER BY id ASC`,
		"11111111-2222-3333-4444-555555555555", 1,
	).Scan(&plans).Error; err != nil {
		t.Fatal(err)
	}
	used := false
	for _, p := range plans {
		if strings.Contains(p.Detail, "idx_nodes_host_system_uuid") {
			used = true
		}
	}
	if !used {
		t.Fatalf("query plan = %+v, want index seek via idx_nodes_host_system_uuid", plans)
	}
}

func TestCrossSourcePersistentConflictDoesNotInvalidateCleanNodeFastPath(t *testing.T) {
	s, err := Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	hostNode, err := s.RegisterNode("host-incumbent-1", HashToken("tok-1"), "host-incumbent-1")
	if err != nil {
		t.Fatal(err)
	}
	cleanNode, err := s.RegisterNode("host-clean-1", HashToken("tok-2"), "host-clean-1")
	if err != nil {
		t.Fatal(err)
	}
	cluster, err := s.CreateKubeCluster(KubeCluster{Name: "ack-persistent"})
	if err != nil {
		t.Fatal(err)
	}
	kubeNode, _, err := s.EnrollKubeNode(cluster.Token, "uid-persistent", "ack-node-conflict")
	if err != nil {
		t.Fatal(err)
	}

	ok := true
	conflictGPU := []proto.GPUInfo{{Index: 0, UUID: "GPU-99999999-1111-2222-3333-444444444444", Name: "NVIDIA H100", Vendor: "nvidia", MemoryTotalBytes: 80 << 30, Healthy: true}}
	cleanGPU := []proto.GPUInfo{{Index: 0, UUID: "GPU-88888888-1111-2222-3333-444444444444", Name: "NVIDIA H100", Vendor: "nvidia", MemoryTotalBytes: 80 << 30, Healthy: true}}

	if err := s.UpdateNodeStatus(hostNode.UUID, proto.NodeStatus{GPUProbeOK: &ok, Sys: proto.SysInfo{Hostname: "h1"}, GPUs: conflictGPU}); err != nil {
		t.Fatal(err)
	}
	// First conflict report introduces the conflict (bumps topologyGen once).
	if err := s.UpdateNodeStatus(kubeNode.UUID, proto.NodeStatus{GPUProbeOK: &ok, Sys: proto.SysInfo{Hostname: "k1", RuntimeDriver: "kube"}, GPUs: conflictGPU}); err != nil {
		t.Fatal(err)
	}
	// Clean node reports and records its steady-state snapshot at the current gen.
	if err := s.UpdateNodeStatus(cleanNode.UUID, proto.NodeStatus{GPUProbeOK: &ok, Sys: proto.SysInfo{Hostname: "c1"}, GPUs: cleanGPU}); err != nil {
		t.Fatal(err)
	}
	cleanSig := crossSourceSignature("", cleanGPU)
	if skip, _ := s.canSkipCrossSourceCheck(cleanNode.ID, cleanSig); !skip {
		t.Fatalf("clean node should hit fast path immediately after recording clean snapshot")
	}

	// Persistent conflicting node reports again with the exact same conflict:
	// refreshing ReportedAt alone must NOT invalidate cleanNode's fast path.
	if err := s.UpdateNodeStatus(kubeNode.UUID, proto.NodeStatus{GPUProbeOK: &ok, Sys: proto.SysInfo{Hostname: "k1", RuntimeDriver: "kube"}, GPUs: conflictGPU}); err != nil {
		t.Fatal(err)
	}
	if skip, _ := s.canSkipCrossSourceCheck(cleanNode.ID, cleanSig); !skip {
		t.Fatalf("persistent unchanged conflict invalidated clean node's fast-path snapshot")
	}

	// Recording clean with a stale gen observed before a concurrent topology
	// bump must not install a snapshot stamped with stale assumptions.
	_, staleGen := s.canSkipCrossSourceCheck(hostNode.ID, "other-sig")
	s.bumpCrossSourceTopology()
	s.recordCrossSourceClean(hostNode.ID, "other-sig", staleGen)
	if skip, _ := s.canSkipCrossSourceCheck(hostNode.ID, "other-sig"); skip {
		t.Fatalf("recordCrossSourceClean cached a snapshot despite topologyGen advancing during check")
	}
}
