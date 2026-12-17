package obsfan

import (
	"fmt"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/tsdb"
)

// write writes one metric's samples of a label set on member.
func (c *cluster) write(t *testing.T, member uint64, metric string, labels map[string]string, points map[int64]float64) {
	t.Helper()
	samples := make([]tsdb.Sample, 0, len(points))
	for ts, v := range points {
		samples = append(samples, tsdb.Sample{Metric: metric, Labels: labels, Value: v, TimeMS: ts})
	}
	if err := c.readers[member].Metrics.WriteBatch(samples); err != nil {
		t.Fatal(err)
	}
}

// ADR 0120 decision 4.2, addendum: at the step in which the agents moved
// from one member to another, both hold the bucket. The merged series takes
// the sample of the member the agents moved to (it holds the next bucket),
// never the larger: a gauge that fell keeps the value it fell to.
func TestABucketTwoMembersHoldTakesTheLaterMembersSample(t *testing.T) {
	c := newCluster(t)
	kv := map[string]string{"instance": "i-1"}
	c.write(t, 1, "kv_usage", kv, map[int64]float64{0: 90, 1000: 90, 2000: 90}) // the bucket at 2000 is the old leader's last
	c.write(t, 2, "kv_usage", kv, map[int64]float64{2500: 10, 3000: 10, 4000: 10})
	res, err := c.readers[2].QueryRange(t.Context(), "kv_usage", nil, 0, 4999, 1000)
	if err != nil || len(res.Series) != 1 {
		t.Fatalf("series = %+v %v", res, err)
	}
	if got := fmt.Sprint(res.Series[0].Points); got != "[{0 90} {1000 90} {2000 10} {3000 10} {4000 10}]" {
		t.Fatalf("points = %s, want the new leader's 10 at 2000", got)
	}

	// At the end of the range no member holds a next bucket: the member
	// whose stretch starts there is the later.
	c.write(t, 3, "kv_usage", map[string]string{"instance": "i-2"}, map[int64]float64{0: 5, 1000: 5})
	c.write(t, 1, "kv_usage", map[string]string{"instance": "i-2"}, map[int64]float64{1500: 1})
	res, err = c.readers[2].QueryRange(t.Context(), "kv_usage", map[string]string{"instance": "i-2"}, 0, 1999, 1000)
	if err != nil || fmt.Sprint(res.Series[0].Points) != "[{0 5} {1000 1}]" {
		t.Fatalf("points at the range's end = %+v %v", res.Series, err)
	}
}

// A counter crossing a leader change stays monotonic, so a rate taken of
// the merged series sees no reset.
func TestACounterAcrossALeaderChangeStaysMonotonic(t *testing.T) {
	c := newCluster(t)
	tokens := map[string]string{"instance": "i-1"}
	c.write(t, 1, "tokens_total", tokens, map[int64]float64{0: 100, 1000: 200, 2000: 300})
	c.write(t, 3, "tokens_total", tokens, map[int64]float64{2600: 360, 3000: 400, 4000: 500})
	res, err := c.readers[1].QueryRange(t.Context(), "tokens_total", nil, 0, 4999, 1000)
	if err != nil {
		t.Fatal(err)
	}
	points := res.Series[0].Points
	for i := 1; i < len(points); i++ {
		if points[i].Value < points[i-1].Value {
			t.Fatalf("the counter fell at %d: %v", points[i].TimeMS, points)
		}
	}
	if points[2].Value != 360 {
		t.Fatalf("the bucket both hold = %v, want the later sample 360", points[2])
	}
}

// Each member's gateway writes its own counters (node="server") at the same
// time: a cluster read keeps them apart by the member that wrote them, so
// rates are taken per gateway and added, never one gateway's counter read
// as another's reset. A single server's keep their labels.
func TestEveryMembersOwnSeriesStaysApart(t *testing.T) {
	c := newCluster(t)
	requests := map[string]string{"deployment": "7", "class": "2xx", "node": ServerNode}
	c.write(t, 1, "gpuworks_proxy_requests_total", requests, map[int64]float64{0: 1000, 1000: 1010})
	c.write(t, 2, "gpuworks_proxy_requests_total", requests, map[int64]float64{0: 5, 1000: 7})
	res, err := c.readers[2].QueryRange(t.Context(), "gpuworks_proxy_requests_total", map[string]string{"deployment": "7"}, 0, 1999, 1000)
	if err != nil || len(res.Series) != 2 {
		t.Fatalf("series = %+v %v", res.Series, err)
	}
	byMember := map[string]string{}
	for _, s := range res.Series {
		byMember[s.Labels[MemberLabel]] = fmt.Sprint(s.Points)
		if s.Labels["node"] != ServerNode || s.Labels["class"] != "2xx" {
			t.Fatalf("labels = %v", s.Labels)
		}
	}
	if byMember[names[1]] != "[{0 1000} {1000 1010}]" || byMember[names[2]] != "[{0 5} {1000 7}]" {
		t.Fatalf("per member = %v", byMember)
	}

	single := c.readers[1]
	single.Members, single.Ask = nil, nil
	res, err = single.QueryRange(t.Context(), "gpuworks_proxy_requests_total", nil, 0, 1999, 1000)
	if err != nil || len(res.Series) != 1 || res.Series[0].Labels[MemberLabel] != "" {
		t.Fatalf("single server = %+v %v", res.Series, err)
	}
}

// The newest sample of each series is the newest any member holds; each
// member's own series stays apart; a member that does not answer is named.
func TestTheNewestSamplesAcrossTheMembers(t *testing.T) {
	c := newCluster(t)
	node := map[string]string{"node": "n1"}
	c.write(t, 1, "mem_avail", node, map[int64]float64{1000: 11})
	c.write(t, 2, "mem_avail", node, map[int64]float64{2000: 22})
	c.write(t, 3, "mem_avail", map[string]string{"node": "n2"}, map[int64]float64{1500: 33})
	inflight := map[string]string{"deployment": "7", "node": ServerNode}
	c.write(t, 1, "inflight", inflight, map[int64]float64{2000: 3})
	c.write(t, 3, "inflight", inflight, map[int64]float64{2000: 4})

	res, err := c.readers[1].LatestMetrics(t.Context(), "mem_avail", nil, 0)
	if err != nil || res.Partial || len(res.Points) != 2 {
		t.Fatalf("latest = %+v %v", res, err)
	}
	got := map[string]float64{}
	for _, p := range res.Points {
		got[p.Labels["node"]] = p.Value
	}
	if got["n1"] != 22 || got["n2"] != 33 {
		t.Fatalf("latest per node = %v", got)
	}
	if res, err = c.readers[1].LatestMetrics(t.Context(), "mem_avail", nil, 0, 1500); err != nil || len(res.Points) != 2 || res.Points[0].Value != 11 {
		t.Fatalf("latest as of 1500 = %+v %v", res.Points, err)
	}
	res, err = c.readers[2].LatestMetrics(t.Context(), "inflight", nil, 0)
	if err != nil || len(res.Points) != 2 || res.Points[0].Value+res.Points[1].Value != 7 {
		t.Fatalf("each gateway's in flight = %+v %v", res.Points, err)
	}
	c.down[2] = true
	res, err = c.readers[1].LatestMetrics(t.Context(), "mem_avail", nil, 0)
	if err != nil || !res.Partial || strings.Join(res.Unavailable, ",") != names[2] || res.Points[0].Value != 11 {
		t.Fatalf("latest with member 2 down = %+v %v", res, err)
	}
}

// Many newest samples come in rounds, each within the bound.
func TestManyNewestSamplesComeInRounds(t *testing.T) {
	c := newCluster(t)
	var samples []tsdb.Sample
	for card := range 3000 {
		samples = append(samples, tsdb.Sample{Metric: "gpu_util", Labels: map[string]string{"node": fmt.Sprintf("node-%04d", card/8), "gpu": fmt.Sprint(card % 8)}, Value: float64(card), TimeMS: 1000})
	}
	if err := c.readers[3].Metrics.WriteBatch(samples); err != nil {
		t.Fatal(err)
	}
	asks := c.asked()
	res, err := c.readers[1].LatestMetrics(t.Context(), "gpu_util", nil, 0)
	if err != nil || res.Partial || len(res.Points) != 3000 {
		t.Fatalf("latest = %d %+v %v", len(res.Points), res.Coverage, err)
	}
	if c.asked()-asks < 4 || c.largest > 64<<10 {
		t.Fatalf("asked %d times, largest answer %d", c.asked()-asks, c.largest)
	}
}

// A view reads through the tsdb.Store interface and keeps which members
// did not answer any of its queries.
func TestAViewNamesTheMembersItsQueriesMissed(t *testing.T) {
	c := newCluster(t)
	c.write(t, 1, "m", map[string]string{"node": "n1"}, map[int64]float64{0: 1})
	c.down[3] = true
	view := c.readers[1].View(t.Context())
	var store tsdb.Store = view
	if _, err := store.QueryRange("m", nil, 0, 999, 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := store.QueryLatest("m", nil, 0); err != nil {
		t.Fatal(err)
	}
	if cover := view.Coverage(); !cover.Partial || strings.Join(cover.Unavailable, ",") != names[3] {
		t.Fatalf("coverage = %+v", cover)
	}
	if store.WriteBatch(nil) == nil || store.Retain(t.Context(), 0) == nil {
		t.Fatal("a view wrote")
	}
}
