package obsfan

import (
	"sort"

	"gpuworks.ai/gpuworks/internal/server/memberdata"
	"gpuworks.ai/gpuworks/internal/server/tsdb"
)

// ServerNode is the node label of the samples a server writes about its own
// process (the gateway's request counters and in-flight gauges, its
// transfer and benchmark samples), as opposed to the samples agents report.
// On a control-plane cluster every member writes these for its own process
// at the same time: they are separate series, not one series received by
// whichever member led.
const ServerNode = "server"

// MemberLabel is the label a cluster read adds to a member's own series
// (ServerNode), naming the member that wrote it.
const MemberLabel = "member"

// ownSeries says a series is one a member writes about its own process.
func ownSeries(labels map[string]string) bool { return labels["node"] == ServerNode }

// seriesLabels are the labels a member's series has in a merged answer: a
// member's own series (ServerNode) is kept apart from the other members'
// by MemberLabel, so the consumers that rate and add counters do so per
// process; every other series is the same series on every member. A
// single server's series keep their labels.
func seriesLabels(labels map[string]string, member memberdata.Member) map[string]string {
	if member.Name == "" || !ownSeries(labels) {
		return labels
	}
	out := make(map[string]string, len(labels)+1)
	for k, v := range labels {
		out[k] = v
	}
	out[MemberLabel] = member.Name
	return out
}

// memberRank orders the members a merge picks a sample from: by ID, so the
// pick does not depend on which member answered first.
type memberRank struct {
	id    uint64
	index int
}

// mergeRange merges the members' parts of a range answer (ADR 0120
// decision 4.2, addendum). A label set several members hold is one series.
// Agents report to one member at a time, so the members' stretches of a
// series meet only at the step in which the agents moved to another member;
// a bucket two members both hold takes one member's sample, never a
// combination of them, picked by pickHolder. Taking one real sample keeps a
// counter monotonic for the rates taken of it and keeps a gauge a value it
// had; a sum or a maximum of the two would be neither.
func mergeRange(parts []memberdata.Part[[]seriesWire]) []tsdb.Series {
	type held struct {
		labels map[string]string
		// byMember holds each member's points of the series.
		byMember map[memberRank]map[int64]float64
	}
	merged := map[string]*held{}
	var order []string
	for i, part := range parts {
		rank := memberRank{id: part.Member.ID, index: i}
		for _, s := range part.Value {
			labels := seriesLabels(s.Labels, part.Member)
			key := labelKey(labels)
			h := merged[key]
			if h == nil {
				h = &held{labels: labels, byMember: map[memberRank]map[int64]float64{}}
				merged[key] = h
				order = append(order, key)
			}
			points := h.byMember[rank]
			if points == nil {
				points = map[int64]float64{}
				h.byMember[rank] = points
			}
			for j, t := range s.Times {
				if j < len(s.Values) {
					points[t] = s.Values[j]
				}
			}
		}
	}
	out := make([]tsdb.Series, 0, len(order))
	for _, key := range order {
		h := merged[key]
		out = append(out, tsdb.Series{Labels: h.labels, Points: pickPoints(h.byMember)})
	}
	return out
}

// pickPoints is one series from its members' points, in time order.
func pickPoints(byMember map[memberRank]map[int64]float64) []tsdb.Point {
	ranks := make([]memberRank, 0, len(byMember))
	seen := map[int64]bool{}
	var times []int64
	for rank, points := range byMember {
		ranks = append(ranks, rank)
		for t := range points {
			if !seen[t] {
				seen[t] = true
				times = append(times, t)
			}
		}
	}
	sort.Slice(ranks, func(i, j int) bool {
		if ranks[i].id != ranks[j].id {
			return ranks[i].id < ranks[j].id
		}
		return ranks[i].index < ranks[j].index
	})
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	out := make([]tsdb.Point, 0, len(times))
	for i, t := range times {
		var holders []memberRank
		for _, rank := range ranks {
			if _, ok := byMember[rank][t]; ok {
				holders = append(holders, rank)
			}
		}
		holder := holders[0]
		if len(holders) > 1 {
			holder = pickHolder(byMember, holders, times, i)
		}
		out = append(out, tsdb.Point{TimeMS: t, Value: byMember[holder][t]})
	}
	return out
}

// pickHolder picks, among the members that hold the bucket times[i], the
// one whose sample in it is the later: a bucket keeps its last sample, and
// the member the agents moved to received after the one they left. That is
// the member that holds the series' next bucket; failing that (the bucket
// is the range's last), the member that does not hold the previous bucket,
// whose stretch starts here. When neither tells them apart, the member with
// the lowest ID.
func pickHolder(byMember map[memberRank]map[int64]float64, holders []memberRank, times []int64, i int) memberRank {
	if i+1 < len(times) {
		for _, h := range holders {
			if _, ok := byMember[h][times[i+1]]; ok {
				return h
			}
		}
	}
	if i > 0 {
		for _, h := range holders {
			if _, ok := byMember[h][times[i-1]]; !ok {
				return h
			}
		}
	}
	return holders[0]
}

// mergeLatest merges the members' newest samples: one per label set, the
// newest of the members' (ties: the member with the lowest ID), with a
// member's own series (ServerNode) kept apart by MemberLabel.
func mergeLatest(parts []memberdata.Part[[]latestWire]) []tsdb.LatestPoint {
	type pick struct {
		point tsdb.LatestPoint
		id    uint64
	}
	merged := map[string]*pick{}
	var order []string
	for _, part := range parts {
		for _, p := range part.Value {
			labels := seriesLabels(p.Labels, part.Member)
			key := labelKey(labels)
			cur := merged[key]
			if cur == nil {
				merged[key] = &pick{point: tsdb.LatestPoint{Labels: labels, Value: p.Value, TimeMS: p.TimeMS}, id: part.Member.ID}
				order = append(order, key)
				continue
			}
			if p.TimeMS > cur.point.TimeMS || (p.TimeMS == cur.point.TimeMS && part.Member.ID < cur.id) {
				*cur = pick{point: tsdb.LatestPoint{Labels: labels, Value: p.Value, TimeMS: p.TimeMS}, id: part.Member.ID}
			}
		}
	}
	sort.Strings(order)
	out := make([]tsdb.LatestPoint, 0, len(order))
	for _, key := range order {
		out = append(out, merged[key].point)
	}
	return out
}
