package monitorapi

import (
	"math"
	"sort"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/deployment"
	"gpuworks.ai/gpuworks/internal/server/monitor"
	"gpuworks.ai/gpuworks/internal/server/tsdb"
)

// This file holds the small monitor.* -> dto.* conversion helpers shared by
// overview.go and deployment.go: null-vs-value pointer helpers,
// timestamp/point conversion, and the derived-display-field functions
// (deploymentPlacement, deploymentState/replicaState)
// that need the raw Inventory neither monitor.ClusterSnapshot nor
// ServiceSnapshot carries in full.

func timeMillis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func seriesFromPoints(points []tsdb.Point) dto.MonitorSeries {
	return dto.MonitorSeries{Labels: map[string]string{}, Points: pointsFromTSDB(points)}
}

func pointsFromTSDB(points []tsdb.Point) []dto.Point {
	out := make([]dto.Point, 0, len(points))
	for _, p := range points {
		out = append(out, dto.Point{float64(p.TimeMS), p.Value})
	}
	return out
}

// lastPoints returns at most n of points' most recent samples, in
// chronological order - the shape a signal tile's sparkline wants (plan
// §6's shared Signal shape).
func lastPoints(points []tsdb.Point, n int) []dto.Point {
	if len(points) > n {
		points = points[len(points)-n:]
	}
	return pointsFromTSDB(points)
}

func gpuCountByNode(gpus []monitor.GPURef) map[string]int {
	out := map[string]int{}
	for _, g := range gpus {
		out[g.NodeUUID]++
	}
	return out
}

func floatPtr(v float64) *float64 { return &v }

// round1 rounds v to one decimal place, used for signal detail percentages
// so the wire never carries raw float64 aggregation noise.
func round1(v float64) float64 { return math.Round(v*10) / 10 }

// collectedFloatPtr is the pointer-nullability half of the wire contract's
// "collected=false carries no value" rule (dto.MonitorSignal's doc comment):
// nil, not a zero-valued pointer, when the underlying Has* flag is false.
func collectedFloatPtr(collected bool, v float64) *float64 {
	if !collected {
		return nil
	}
	return floatPtr(v)
}

// ttftTpotValuePtr is collectedFloatPtr with one more nullability case
// specific to the ttft/tpot signals: even when collected is true, the value
// is omitted (nil) when noRecent is set - the diagnosis window itself
// produced no fresh quantile-gauge sample (see monitor.ClusterSignals'
// TTFTNoRecent/TPOTNoRecent doc comment and dto.MonitorSignal's), so a "0ms"
// p95 would misreport an instant response rather than "nothing completed
// this window".
func ttftTpotValuePtr(collected, noRecent bool, v float64) *float64 {
	if !collected || noRecent {
		return nil
	}
	return floatPtr(v)
}

// noRecentRequestsDetail is the detail.no_recent_requests = true marker
// (dto.MonitorSignal's doc comment) when noRecent is set, nil (omitted)
// otherwise - the same value/severity nullability rule applied to this one
// detail key.
func noRecentRequestsDetail(noRecent bool) map[string]any {
	if !noRecent {
		return nil
	}
	return map[string]any{"no_recent_requests": true}
}

// addNoRecentRequests folds the no_recent_requests marker into an
// already-built detail map in place (error_rate's own 5xx/429/asleep_503
// breakdown, which must keep its other keys rather than being replaced) -
// noRecentRequestsDetail's sibling for callers that already have a
// non-nil map to extend instead of a fresh one to build.
func addNoRecentRequests(detail map[string]any, noRecent bool) {
	if !noRecent {
		return
	}
	detail["no_recent_requests"] = true
}

// mergeDetail combines any number of detail maps (each possibly nil) into
// one, or nil (omitted on the wire) when every input was nil/empty - ttft/
// tpot's own shape, which independently decides upper_bound and
// no_recent_requests and needs both in the same Detail map.
func mergeDetail(maps ...map[string]any) map[string]any {
	var out map[string]any
	for _, m := range maps {
		for k, v := range m {
			if out == nil {
				out = map[string]any{}
			}
			out[k] = v
		}
	}
	return out
}

// deploymentPlacement states where a deployment runs as facts
// (dto.MonitorPlacement), not a display string: the client formats and
// localises them. Nodes follow node-rank order: replicas (DistGroup) in the
// order they first appear among the instances, each replica's ranks leader
// first, every node named once. Node names fall back to instance-derived ones
// exactly like monitor.resolveNodeNames does, since the app-side adapter
// always leaves DeploymentRef.NodeNames empty.
func deploymentPlacement(dep monitor.DeploymentRef, instances []monitor.InstanceRef, nodeNames map[string]string) dto.MonitorPlacement {
	// groupOf numbers each replica by first appearance; a single-node
	// instance (no DistGroup) is a replica of its own.
	groupOf := make([]int, len(instances))
	index := map[string]int{}
	groupSize := map[int]int{}
	gpus := 0
	for i, inst := range instances {
		g, seen := index[inst.DistGroup]
		if inst.DistGroup == "" || !seen {
			g = len(groupSize)
			if inst.DistGroup != "" {
				index[inst.DistGroup] = g
			}
		}
		groupOf[i] = g
		groupSize[g]++
		gpus = max(gpus, len(inst.GPUIndexes))
	}
	nnodes := 0
	for i, inst := range instances {
		nnodes = max(nnodes, groupSize[groupOf[i]], inst.NNodes)
	}
	order := make([]int, len(instances))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		ia, ib := order[a], order[b]
		if groupOf[ia] != groupOf[ib] {
			return groupOf[ia] < groupOf[ib]
		}
		return instances[ia].NodeRank < instances[ib].NodeRank
	})
	names := dep.NodeNames
	if len(names) == 0 {
		names = []string{}
		seen := map[string]bool{}
		for _, i := range order {
			uuid := instances[i].NodeUUID
			name := nodeNames[uuid]
			if name == "" {
				name = uuid
			}
			if name != "" && !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return dto.MonitorPlacement{Nodes: names, NNodes: nnodes, GPUsPerNode: gpus, TensorParallel: dep.TensorParallel}
}

// deploymentState is the state the deployment list shows
// (monitor.DeploymentRef.State, deployment.EffectiveState) in the
// running|starting|stopped|failed|asleep|offline vocabulary the wire
// contract's services[].state carries (replicaState below is its
// per-instance sibling for replicas[].state). It derives nothing of its own,
// so the monitor cannot read a deployment differently from its list row: a
// deployment reads asleep exactly when the gateway refuses it for sleep.
func deploymentState(dep monitor.DeploymentRef) string {
	switch dep.State {
	case serviceRunning, serviceOffline, serviceFailed:
		return dep.State
	case "asleep", "sleeping":
		return serviceAsleep
	case "pending", "pulling", "starting", deployment.StatePartial:
		// A partial PD deployment still needs a required role before it can serve.
		return serviceStarting
	default: // stopped, deleting
		return serviceStopped
	}
}

// The service states deploymentState returns. serviceStates lists them all;
// a state added to deploymentState is added here, and
// TestDeploymentStateStaysWithinServiceStates fails until it is.
const (
	serviceRunning  = "running"
	serviceStarting = "starting"
	serviceAsleep   = "asleep"
	serviceOffline  = "offline"
	serviceFailed   = "failed"
	serviceStopped  = "stopped"
)

// serviceStates is deploymentState's whole vocabulary in the order the
// overview's state summary lists it: serving first, then the ones that need
// a look, then the deliberately stopped.
var serviceStates = []string{serviceRunning, serviceStarting, serviceAsleep, serviceOffline, serviceFailed, serviceStopped}

// stateCountsDTO counts the overview's own rows by state, one entry per
// serviceStates state: it reads nothing beyond the rows already built.
func stateCountsDTO(rows []dto.MonitorServiceRow) []dto.MonitorStateCount {
	counts := make(map[string]int, len(serviceStates))
	for _, row := range rows {
		counts[row.State]++
	}
	out := make([]dto.MonitorStateCount, 0, len(serviceStates))
	for _, state := range serviceStates {
		out = append(out, dto.MonitorStateCount{State: state, Count: counts[state]})
	}
	return out
}

// replicaState is deploymentState's per-instance sibling, for
// replicas[].state in the /monitor/deployments/{id} response.
func replicaState(inst monitor.InstanceRef) string {
	switch {
	case inst.State == proto.InstFailed:
		return "failed"
	case inst.State == proto.InstRunning && inst.Asleep:
		return "asleep"
	case inst.State == proto.InstRunning:
		return "running"
	case inst.State == proto.InstPending, inst.State == proto.InstPulling, inst.State == proto.InstStarting, inst.State == proto.InstOptimizing:
		return "starting"
	default:
		return "stopped"
	}
}
