package memberdata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// three is a cluster of three members as member 1 knows it.
func three(context.Context) ([]Member, error) {
	return []Member{{ID: 2, Name: "m2:9001"}, {ID: 1, Name: "m1:9001", Self: true}, {ID: 3, Name: "m3:9001"}}, nil
}

var errDown = errors.New("dial: connection refused")

// A read asks every member at once, this one first; a member that fails
// or keeps silent past the wait is named, never read as having nothing.
func TestFanOutNamesTheMembersThatDidNotAnswer(t *testing.T) {
	var asked atomic.Int32
	got, err := FanOut[string]{Members: three, Wait: 50 * time.Millisecond, Answer: func(ctx context.Context, m Member) (string, error) {
		asked.Add(1)
		switch m.ID {
		case 2:
			return "", errDown
		case 3:
			<-ctx.Done() // silent until the wait ends
			return "late", ctx.Err()
		}
		return "own", nil
	}}.Gather(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if asked.Load() != 3 || len(got.Parts) != 1 || got.Parts[0].Value != "own" || !got.Parts[0].Member.Self {
		t.Fatalf("parts = %+v", got.Parts)
	}
	if !got.Partial || strings.Join(got.Unavailable, ",") != "m2:9001,m3:9001" {
		t.Fatalf("coverage = %+v", got.Coverage)
	}
}

// This member's own failure is the read's; a single server reads itself
// alone and whole; a member that cannot list the others reads itself and
// says the answer is partial without names.
func TestFanOutOwnFailureSingleServerAndUnknownMembership(t *testing.T) {
	own := errors.New("logs.db: disk I/O error")
	if _, err := (FanOut[int]{Members: three, Answer: func(_ context.Context, m Member) (int, error) {
		if m.Self {
			return 0, own
		}
		return 1, nil
	}}).Gather(t.Context()); !errors.Is(err, own) {
		t.Fatalf("own failure = %v", err)
	}
	for name, list := range map[string]MemberList{
		"nil":  nil,
		"none": func(context.Context) ([]Member, error) { return nil, nil },
	} {
		got, err := FanOut[int]{Members: list, Answer: func(_ context.Context, m Member) (int, error) {
			if !m.Self {
				t.Fatalf("%s: asked %+v", name, m)
			}
			return 7, nil
		}}.Gather(t.Context())
		if err != nil || len(got.Parts) != 1 || got.Parts[0].Value != 7 || got.Partial || got.Unavailable != nil {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
	}
	got, err := FanOut[int]{Members: func(context.Context) ([]Member, error) { return nil, errors.New("route not up") },
		Answer: func(context.Context, Member) (int, error) { return 7, nil }}.Gather(t.Context())
	if err != nil || len(got.Parts) != 1 || !got.Partial || len(got.Unavailable) != 0 {
		t.Fatalf("unknown membership = %+v %v", got, err)
	}
	// A list that does not mark this member still reads it.
	got, err = FanOut[int]{Members: func(context.Context) ([]Member, error) { return []Member{{ID: 9, Name: "m9"}}, nil },
		Answer: func(_ context.Context, m Member) (int, error) { return int(m.ID), nil }}.Gather(t.Context())
	if err != nil || len(got.Parts) != 2 || !got.Parts[0].Member.Self || got.Parts[1].Value != 9 {
		t.Fatalf("self not listed = %+v %v", got, err)
	}
}

// FitPrefix keeps the longest prefix that fits and never more than limit.
func TestFitPrefixKeepsTheLongestPrefixThatFits(t *testing.T) {
	items := make([]string, 200)
	for i := range items {
		items[i] = strings.Repeat("x", i%17)
	}
	encode := func(s []string) ([]byte, error) { return json.Marshal(s) }
	for _, limit := range []int{2, 3, 40, 1000, 1 << 20} {
		n, raw, err := FitPrefix(items, limit, encode)
		if err != nil {
			t.Fatal(err)
		}
		whole, _ := encode(items[:n])
		if string(raw) != string(whole) || len(raw) > limit {
			t.Fatalf("limit %d: n=%d len=%d", limit, n, len(raw))
		}
		if n < len(items) {
			if more, _ := encode(items[:n+1]); len(more) <= limit {
				t.Fatalf("limit %d: %d fit but %d kept", limit, n+1, n)
			}
		}
	}
	if _, _, err := FitPrefix(items, 1, encode); err == nil {
		t.Fatal("an empty answer larger than the limit fit")
	}
}

// row is an item of a paged read: its time, newest first, and which
// member keeps it.
type row struct {
	T      int64  `json:"t"`
	Member uint64 `json:"m"`
	N      int    `json:"n"`
}

// memberRows are each member's rows newest first, served by position the
// way a store's keyset page is: the rows strictly after the position.
type memberRows struct {
	rows map[uint64][]row
	down map[uint64]bool
	// cap bounds a member's page as the answer bound would.
	cap int
}

func (s *memberRows) pages() Pages[row] {
	return Pages[row]{
		Members: three,
		Ask: func(_ context.Context, m Member, after json.RawMessage, limit int) (MemberPage[row], error) {
			if s.down[m.ID] {
				return MemberPage[row]{}, errDown
			}
			rows := s.rows[m.ID]
			start := 0
			if after != nil {
				var at int
				if err := json.Unmarshal(after, &at); err != nil {
					return MemberPage[row]{}, err
				}
				start = at + 1
			}
			if s.cap > 0 && limit > s.cap {
				limit = s.cap
			}
			end := min(start+limit, len(rows))
			return MemberPage[row]{Items: rows[start:end], More: end < len(rows)}, nil
		},
		Before:   func(a, b row) bool { return a.T > b.T || (a.T == b.T && a.Member < b.Member) },
		Position: func(r row) (json.RawMessage, error) { return json.Marshal(r.N) },
	}
}

// newMemberRows spreads n rows over three members at random times.
func newMemberRows(seed uint64, n int) (*memberRows, []row) {
	rng := rand.New(rand.NewPCG(seed, seed))
	s := &memberRows{rows: map[uint64][]row{}, down: map[uint64]bool{}}
	var all []row
	for range n {
		r := row{T: rng.Int64N(1000), Member: uint64(1 + rng.IntN(3))}
		all = append(all, r)
	}
	sort.SliceStable(all, func(i, j int) bool {
		return all[i].T > all[j].T || (all[i].T == all[j].T && all[i].Member < all[j].Member)
	})
	for i := range all {
		r := all[i]
		r.N = len(s.rows[r.Member])
		all[i] = r
		s.rows[r.Member] = append(s.rows[r.Member], r)
	}
	return s, all
}

// Paging every member to the end gives every row once, in the merged order,
// whatever the page size and however small a member's page is cut.
func TestPagesMergeEveryMembersRowsOnceInOrder(t *testing.T) {
	for seed := range uint64(40) {
		s, want := newMemberRows(seed, 1+int(seed*7%120))
		s.cap = 1 + int(seed%5)
		limit := 1 + int(seed%13)
		var got []row
		cursor, _ := ParseCursor("")
		for pages := 0; ; pages++ {
			if pages > 1000 {
				t.Fatalf("seed %d: no end", seed)
			}
			page, err := s.pages().Next(t.Context(), cursor, limit)
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Items) > limit || page.Partial {
				t.Fatalf("seed %d: page of %d, partial %v", seed, len(page.Items), page.Partial)
			}
			for _, item := range page.Items {
				if item.Member.ID != item.Item.Member {
					t.Fatalf("seed %d: %+v named %+v", seed, item.Item, item.Member)
				}
				got = append(got, item.Item)
			}
			if !page.More {
				break
			}
			// The cursor travels as a client carries it.
			if cursor, err = ParseCursor(page.Next.Encode()); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("seed %d: got %d rows, want %d\n got %v\nwant %v", seed, len(got), len(want), got, want)
		}
	}
}

// ADR 0120 decision 4.2: a member that stops answering midway is named,
// keeps its position in the cursor, and the page after it is back goes on
// from there; no row is lost or given twice.
func TestPagesKeepASilentMembersPositionAndResumeFromIt(t *testing.T) {
	s, want := newMemberRows(99, 90)
	limit := 10
	var got []row
	cursor, _ := ParseCursor("")
	sawPartial := false
	for pages := 0; pages < 100; pages++ {
		s.down[3] = pages >= 2 && pages < 5
		page, err := s.pages().Next(t.Context(), cursor, limit)
		if err != nil {
			t.Fatal(err)
		}
		if s.down[3] {
			sawPartial = true
			if !page.Partial || strings.Join(page.Unavailable, ",") != "m3:9001" {
				t.Fatalf("page %d with member 3 down: %+v", pages, page.Coverage)
			}
			for _, item := range page.Items {
				if item.Member.ID == 3 {
					t.Fatalf("page %d: a row of the silent member", pages)
				}
			}
		}
		for _, item := range page.Items {
			got = append(got, item.Item)
		}
		cursor, _ = ParseCursor(page.Next.Encode())
		if !page.More && !page.Partial {
			break
		}
	}
	if !sawPartial {
		t.Fatal("member 3 was never down")
	}
	// Every row once. While member 3 was silent the others went on, so
	// its rows come later than their time; each member's own stay in order.
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d", len(got), len(want))
	}
	seen := map[[2]uint64]bool{}
	last := map[uint64]int{}
	for _, r := range got {
		key := [2]uint64{r.Member, uint64(r.N)}
		if seen[key] {
			t.Fatalf("row %+v twice", r)
		}
		seen[key] = true
		if n, ok := last[r.Member]; ok && r.N != n+1 {
			t.Fatalf("member %d jumped from row %d to %d", r.Member, n, r.N)
		}
		last[r.Member] = r.N
	}
}

// A cursor round-trips, a member without a position starts where a
// StartingAt cursor says, and a cursor no page gave is refused.
func TestCursorRoundTripsAndRefusesWhatNoPageGave(t *testing.T) {
	c := StartingAt(json.RawMessage(`{"ts":5}`))
	c.positions[2] = json.RawMessage(`{"ts":9}`)
	c.done[3] = true
	back, err := ParseCursor(c.Encode())
	if err != nil {
		t.Fatal(err)
	}
	if string(back.Position(2)) != `{"ts":9}` || string(back.Position(1)) != `{"ts":5}` || !back.done[3] {
		t.Fatalf("cursor = %+v", back)
	}
	for _, bad := range []string{"%%%", "bm90IGpzb24", "eyJwIjp7IngiOiIxIn19"} {
		if _, err := ParseCursor(bad); !errors.Is(err, ErrCursorInvalid) {
			t.Fatalf("cursor %q = %v", bad, err)
		}
	}
}

// Collect reads each member's part in rounds and merges them; a member
// that stops midway, or whose part does not end within the bound, is named
// and none of its rounds is kept.
func TestCollectMergesRoundsAndDropsAMemberCutMidway(t *testing.T) {
	ask := func(stopAt map[uint64]int, endless uint64) func(context.Context, Member, json.RawMessage) (Chunk[[]int], error) {
		return func(_ context.Context, m Member, after json.RawMessage) (Chunk[[]int], error) {
			round := 0
			if after != nil {
				_ = json.Unmarshal(after, &round)
			}
			if stop, ok := stopAt[m.ID]; ok && round == stop {
				return Chunk[[]int]{}, errDown
			}
			chunk := Chunk[[]int]{Value: []int{int(m.ID)*100 + round}}
			if round < 2 || m.ID == endless {
				chunk.Next, _ = json.Marshal(round + 1)
			}
			return chunk, nil
		}
	}
	merge := func(into *[]int, round []int) { *into = append(*into, round...) }
	got, err := Collect[[]int]{Members: three, Ask: ask(map[uint64]int{2: 1}, 3), Merge: merge, Rounds: 8}.Gather(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Parts) != 1 || fmt.Sprint(got.Parts[0].Value) != "[100 101 102]" {
		t.Fatalf("parts = %+v", got.Parts)
	}
	if strings.Join(got.Unavailable, ",") != "m2:9001,m3:9001" {
		t.Fatalf("unavailable = %v", got.Unavailable)
	}
}
