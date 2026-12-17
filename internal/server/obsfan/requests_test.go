package obsfan

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/tenantscope"
	"gpuworks.ai/gpuworks/internal/server/tracecontext"
	"gpuworks.ai/gpuworks/internal/server/uxrecord"
	"gpuworks.ai/gpuworks/internal/server/uxstore"
)

// withRequests gives each member of c its own ux.db, and a lookup scope of
// deployment 7 for tenant 1 and none for any other.
func withRequests(t *testing.T, c *cluster) {
	t.Helper()
	for id, r := range c.readers {
		ux, err := uxstore.Open(filepath.Join(t.TempDir(), fmt.Sprintf("ux-%d.db", id)), uxstore.Options{RowsPerSecond: 1 << 20})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ux.Close() })
		r.Requests = ux
		r.Scope = func(tenant uint) (tenantscope.Deployments, tenantscope.Keys, error) {
			if tenant != 1 {
				return tenantscope.Deployments{}, tenantscope.Keys{}, nil
			}
			return tenantscope.NewDeployments([]uint{7}), tenantscope.NewKeys(nil, true), nil
		}
	}
}

// observe records n finished requests of deployment 7 on member, one per
// second from fromMS on, all of one trace.
func (c *cluster) observe(t *testing.T, member uint64, fromMS int64, n int, trace tracecontext.TraceID) {
	t.Helper()
	ux := c.readers[member].Requests
	for i := range n {
		ux.Observe(uxrecord.Request{
			ID: fmt.Sprintf("m%d-%d", member, i), Trace: tracecontext.Span{Trace: trace}, ReceivedMS: fromMS + int64(i)*1000,
			DeploymentID: 7, Stream: true, Status: 200,
			DispatchMS: 1, FirstByteMS: 20, FirstThinkMS: uxrecord.Unknown, FirstAnswerMS: 30, LastChunkMS: 300, EndMS: 301,
			Usage: true, PromptTokens: 1000, CompletionTokens: 50, CachedTokens: 600, ReasoningTokens: uxrecord.Unknown,
			EngineQueueMS: uxrecord.Unknown, EnginePrefillMS: uxrecord.Unknown, EngineDecodeMS: uxrecord.Unknown, Weight: 1,
		})
	}
	if err := ux.Sync(); err != nil {
		t.Fatal(err)
	}
}

func uxTime() time.Time { return time.Now() }

// requestDay is a time inside the request store's retention: an hour ago.
func requestDay(t *testing.T) int64 {
	t.Helper()
	return uxTime().Add(-time.Hour).UnixMilli()
}

// GWKS-797 b: request records stay on the member whose gateway received
// them. Paging a deployment's requests on any member reads every member's,
// newest first, each once, and a member that stops answering is named and
// resumed from where it stopped.
func TestRequestPagesReadEveryMembersRecordsAndResumeASilentOne(t *testing.T) {
	c := newCluster(t)
	withRequests(t, c)
	trace := tracecontext.NewTraceID(uxTime())
	start := requestDay(t)
	c.observe(t, 1, start, 40, trace)
	c.observe(t, 2, start+40_000, 30, trace)
	c.observe(t, 3, start+500, 20, trace)
	q := uxstore.RequestQuery{DeploymentID: 7, FromMS: start - 1, ToMS: start + 100_000, Limit: 25}

	seen := map[string]bool{}
	var last int64 = 1 << 62
	cursor := ""
	sawPartial := false
	for page := 0; ; page++ {
		if page > 50 {
			t.Fatal("the pages did not end")
		}
		c.down[3] = page == 1
		res, err := c.readers[2].RequestPage(t.Context(), q, cursor)
		if err != nil {
			t.Fatal(err)
		}
		if c.down[3] {
			sawPartial = true
			if !res.Partial || strings.Join(res.Unavailable, ",") != names[3] || res.Cursor == "" {
				t.Fatalf("page with member 3 down = %+v", res.Coverage)
			}
		}
		for _, r := range res.Requests {
			if seen[r.ID] {
				t.Fatalf("%s given twice", r.ID)
			}
			seen[r.ID] = true
			if !c.down[3] && !sawPartial && r.ReceivedMS > last {
				t.Fatalf("%s out of order", r.ID)
			}
			last = r.ReceivedMS
			if want := names[uint64(r.ID[1]-'0')]; r.Member != want {
				t.Fatalf("%s named %q, want %q", r.ID, r.Member, want)
			}
		}
		if res.Cursor == "" {
			break
		}
		cursor = res.Cursor
	}
	if len(seen) != 90 || !sawPartial {
		t.Fatalf("requests = %d, partial seen %v", len(seen), sawPartial)
	}
	if _, err := c.readers[2].RequestPage(t.Context(), q, "not-a-cursor"); !errors.Is(err, uxstore.ErrBadQuery) {
		t.Fatalf("a cursor no page gave = %v", err)
	}
}

// The counts, the distributions and the latency sums add up every member's;
// a member that does not answer is named and its part left out, not zero.
func TestRequestCountsGridsAndLatencyAddEveryMembers(t *testing.T) {
	c := newCluster(t)
	withRequests(t, c)
	trace := tracecontext.NewTraceID(uxTime())
	start := requestDay(t)
	c.observe(t, 1, start, 4, trace)
	c.observe(t, 2, start, 5, trace)
	c.observe(t, 3, start, 6, trace)
	from, to := start-600_000, start+600_000

	counts, err := c.readers[1].RequestCoverage(t.Context(), 7, from, to)
	if err != nil || counts.Partial || counts.Stats.Total != 15 || counts.Stats.WithUsage != 15 {
		t.Fatalf("counts = %+v %v", counts, err)
	}
	grid, err := c.readers[1].RequestGrid(t.Context(), uxstore.GridQuery{DeploymentID: 7, Kind: uxrecord.GridIO, FromMS: from, ToMS: to})
	if err != nil || len(grid.Cells) != 1 || grid.Cells[0].N != 15 {
		t.Fatalf("grid = %+v %v", grid, err)
	}
	latency, err := c.readers[1].RequestLatency(t.Context(), 7, from, to)
	if err != nil || latency.Sums.Requests != 15 {
		t.Fatalf("latency = %+v %v", latency, err)
	}
	byDeployment, cover, err := c.readers[1].RequestsByDeployment(t.Context(), from, to)
	if err != nil || cover.Partial || byDeployment[7] != 15 {
		t.Fatalf("by deployment = %v %+v %v", byDeployment, cover, err)
	}
	earliest, ok, _, err := c.readers[1].EarliestRequestDay(t.Context())
	if err != nil || !ok || earliest > start {
		t.Fatalf("earliest = %d %v %v", earliest, ok, err)
	}

	c.down[2] = true
	counts, err = c.readers[1].RequestCoverage(t.Context(), 7, from, to)
	if err != nil || !counts.Partial || strings.Join(counts.Unavailable, ",") != names[2] || counts.Stats.Total != 10 {
		t.Fatalf("counts with member 2 down = %+v %v", counts, err)
	}
	grid, err = c.readers[1].RequestGrid(t.Context(), uxstore.GridQuery{DeploymentID: 7, Kind: uxrecord.GridIO, FromMS: from, ToMS: to})
	if err != nil || !grid.Partial || grid.Cells[0].N != 10 {
		t.Fatalf("grid with member 2 down = %+v %v", grid, err)
	}
}

// A lookup finds a trace's requests on every member, each member reading
// the tenant's scope itself; another tenant finds none.
func TestALookupFindsATracesRequestsOnEveryMember(t *testing.T) {
	c := newCluster(t)
	withRequests(t, c)
	now := uxTime()
	trace := tracecontext.NewTraceID(now)
	start := requestDay(t)
	c.observe(t, 1, start, 2, trace)
	c.observe(t, 3, start+10_000, 3, trace)
	q := uxstore.LookupQuery{TraceID: trace, FromMS: start - 1, ToMS: start + 60_000}

	found, err := c.readers[2].LookupRequests(t.Context(), 1, q)
	if err != nil || found.Partial || len(found.Requests) != 5 || found.Requests[0].ID != "m3-2" || found.Requests[0].Member != names[3] {
		t.Fatalf("lookup = %+v %v", found, err)
	}
	other, err := c.readers[2].LookupRequests(t.Context(), 2, q)
	if err != nil || len(other.Requests) != 0 {
		t.Fatalf("another tenant's lookup = %+v %v", other, err)
	}
	q.Limit = 3
	if found, err = c.readers[2].LookupRequests(t.Context(), 1, q); err != nil || len(found.Requests) != 3 {
		t.Fatalf("limited lookup = %d %v", len(found.Requests), err)
	}
}

// A member's request page larger than an answer comes cut to the bound and
// the rest follows on the next page.
func TestARequestPageLargerThanAnAnswerComesCut(t *testing.T) {
	c := newCluster(t)
	withRequests(t, c)
	trace := tracecontext.NewTraceID(uxTime())
	start := requestDay(t)
	c.observe(t, 3, start, 400, trace)
	q := uxstore.RequestQuery{DeploymentID: 7, FromMS: start - 1, ToMS: start + 1_000_000, Limit: uxstore.MaxRequestLimit}
	total, pages, cursor := 0, 0, ""
	for {
		res, err := c.readers[1].RequestPage(t.Context(), q, cursor)
		if err != nil || res.Partial {
			t.Fatalf("page = %+v %v", res.Coverage, err)
		}
		total += len(res.Requests)
		pages++
		if res.Cursor == "" {
			break
		}
		cursor = res.Cursor
	}
	if total != 400 || c.largest > 64<<10 {
		t.Fatalf("requests %d in %d pages, largest answer %d", total, pages, c.largest)
	}
}
