package diagnostics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/memberdata"
)

// keepBundle writes a ready collection into m's directory as a finished
// collection leaves it: its manifest and its archive.
func keepBundle(t *testing.T, m *Manager, id string, created time.Time, archive []byte, items ...BundleItem) Bundle {
	t.Helper()
	if items == nil {
		items = []BundleItem{}
	}
	b := Bundle{ID: id, RequestedBy: "admin", CreatedAt: created, From: created.Add(-time.Hour), To: created, State: "ready", SizeBytes: int64(len(archive)),
		Deployments: []uint{}, Instances: []string{}, Nodes: []string{}, Items: items}
	if err := os.MkdirAll(m.BundleDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(b)
	if err := os.WriteFile(m.bundleManifest(id), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.bundleArchive(id), archive, 0o600); err != nil {
		t.Fatal(err)
	}
	return b
}

// peerCluster stands in for the member route between managers: a question
// reaches the other manager's AnswerBundles through the route's bound, a
// download its OpenBundle. A member in down answers nothing; one in noStream
// answers questions but fails a download. Members are asked at once
// (askMembers), so the route reads and counts under mu; a test changes
// down, noStream and limit only between calls.
type peerCluster struct {
	members  []ClusterMember
	managers map[uint64]*Manager
	mu       sync.Mutex
	down     map[uint64]bool
	noStream map[uint64]bool
	limit    int
	asked    map[uint64]int
}

type peerView struct {
	c    *peerCluster
	self uint64
}

func (v peerView) Members(context.Context) ([]memberdata.Member, error) {
	out := make([]memberdata.Member, len(v.c.members))
	for i, m := range v.c.members {
		out[i] = memberdata.Member{ID: m.ID, Name: MemberName(m), Self: m.ID == v.self}
	}
	return out, nil
}

func (v peerView) AskBundles(_ context.Context, member memberdata.Member, question []byte) ([]byte, error) {
	v.c.mu.Lock()
	v.c.asked[member.ID]++
	down, limit := v.c.down[member.ID], v.c.limit
	v.c.mu.Unlock()
	if down {
		return nil, errors.New("dial: connection refused")
	}
	return v.c.managers[member.ID].AnswerBundles(question, limit)
}

func (v peerView) OpenBundle(_ context.Context, member memberdata.Member, id string) (io.ReadCloser, int64, error) {
	v.c.mu.Lock()
	refused := v.c.down[member.ID] || v.c.noStream[member.ID]
	v.c.mu.Unlock()
	if refused {
		return nil, 0, errors.New("dial: connection refused")
	}
	f, b, err := v.c.managers[member.ID].OpenBundle(id)
	if err != nil {
		return nil, 0, err
	}
	return f, b.SizeBytes, nil
}

func newPeerCluster(t *testing.T) *peerCluster {
	c := &peerCluster{
		members:  []ClusterMember{{ID: 1, Address: "member-a:9001"}, {ID: 2, Address: "member-b:9001"}, {ID: 3, Address: "member-c:9001"}},
		managers: map[uint64]*Manager{}, down: map[uint64]bool{}, noStream: map[uint64]bool{}, limit: 64 << 10, asked: map[uint64]int{},
	}
	for _, member := range c.members {
		m := NewManager(t.TempDir(), nil, nil, nil, slog.New(slog.DiscardHandler))
		m.SetBundlePeers(peerView{c: c, self: member.ID})
		c.managers[member.ID] = m
	}
	return c
}

// ADR 0120 decision 3: every member keeps its own collections; the list on
// any member names all three with the member that keeps each, and a member
// that does not answer is named apart, its collections not passed off as
// none.
func TestEveryMembersCollectionsAreListedWithTheMemberThatKeepsThem(t *testing.T) {
	c := newPeerCluster(t)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	keepBundle(t, c.managers[1], "bundle-a", base, []byte("a"))
	keepBundle(t, c.managers[2], "bundle-b", base.Add(time.Minute), []byte("b"))
	keepBundle(t, c.managers[3], "bundle-c", base.Add(2*time.Minute), []byte("c"))
	for _, on := range []uint64{1, 2, 3} {
		list := c.managers[on].ListBundles(t.Context())
		var got []string
		for _, b := range list.Bundles {
			got = append(got, b.ID+"@"+b.Member)
			if b.Local() != (b.Member == MemberName(c.members[on-1])) {
				t.Fatalf("on member %d, %s local = %v", on, b.ID, b.Local())
			}
		}
		if strings.Join(got, ",") != "bundle-c@member-c:9001,bundle-b@member-b:9001,bundle-a@member-a:9001" || len(list.Unavailable) != 0 {
			t.Fatalf("list on member %d = %v, unavailable %v", on, got, list.Unavailable)
		}
	}
	c.down[3] = true
	list := c.managers[1].ListBundles(t.Context())
	if len(list.Bundles) != 2 || strings.Join(list.Unavailable, ",") != "member-c:9001" {
		t.Fatalf("list with member 3 down = %+v", list)
	}
}

// A collection kept on another member is found there and streamed from it
// whole; one the only silent member may keep is that member's to answer
// for, and one no member keeps is not found.
func TestACollectionIsOpenedFromTheMemberThatKeepsIt(t *testing.T) {
	c := newPeerCluster(t)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	archive := bytes.Repeat([]byte("diagnostics"), 1<<12)
	keepBundle(t, c.managers[2], "bundle-b", base, archive)
	keepBundle(t, c.managers[3], "bundle-c", base, []byte("c"))

	kept, err := c.managers[1].LocateBundle(t.Context(), "bundle-b")
	if err != nil || kept.Local() || kept.Member != "member-b:9001" || kept.State != "ready" {
		t.Fatalf("locate = %+v %v", kept, err)
	}
	body, size, err := c.managers[1].OpenKeptBundle(t.Context(), kept)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(body)
	_ = body.Close()
	if size != int64(len(archive)) || !bytes.Equal(got, archive) {
		t.Fatalf("streamed %d bytes (size %d), want the %d of the archive", len(got), size, len(archive))
	}

	c.noStream[2] = true
	var unavailable *BundleMemberUnavailableError
	if _, _, err := c.managers[1].OpenKeptBundle(t.Context(), kept); !errors.As(err, &unavailable) || strings.Join(unavailable.Members, ",") != "member-b:9001" {
		t.Fatalf("open with member 2 not streaming = %v", err)
	}

	c.down[3] = true
	if _, err := c.managers[1].LocateBundle(t.Context(), "bundle-c"); !errors.As(err, &unavailable) || strings.Join(unavailable.Members, ",") != "member-c:9001" {
		t.Fatalf("locate on a silent member = %v", err)
	}
	c.down[3] = false
	if _, err := c.managers[1].LocateBundle(t.Context(), "bundle-x"); !errors.Is(err, ErrBundleNotFound) {
		t.Fatalf("locate of nothing = %v", err)
	}
	if _, err := c.managers[1].LocateBundle(t.Context(), "../etc"); !errors.Is(err, ErrBundleNotFound) {
		t.Fatalf("locate of a bad id = %v", err)
	}
	if _, _, err := c.managers[1].OpenKeptBundle(t.Context(), KeptBundle{member: memberdata.Member{Self: true}}); err == nil {
		t.Fatal("a local collection opened as another member's")
	}
}

// The member route bounds an answer (64 KiB): long evidence is cut first,
// then the items of the oldest collections, which the answer names; every
// collection stays in the list. A list that cannot fit at all is an error,
// so the asking member names this one as not answering.
func TestAMembersAnswerFitsTheRouteBound(t *testing.T) {
	c := newPeerCluster(t)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	long := strings.Repeat("e", 4096)
	items := func(n int) []BundleItem {
		out := make([]BundleItem, n)
		for i := range out {
			out[i] = BundleItem{Path: "nodes/n" + strings.Repeat("x", 40) + string(rune('a'+i%26)), Status: "fail", Code: "DIAGNOSTICS_ITEM_READ_FAILED", Evidence: long}
		}
		return out
	}
	keepBundle(t, c.managers[2], "old", base, []byte("o"), items(120)...)
	keepBundle(t, c.managers[2], "new", base.Add(time.Hour), []byte("n"), items(20)...)
	c.limit = 16 << 10

	list := c.managers[1].ListBundles(t.Context())
	if len(list.Unavailable) != 0 || len(list.Bundles) != 2 {
		t.Fatalf("list = %+v", list)
	}
	newest, oldest := list.Bundles[0], list.Bundles[1]
	if newest.ID != "new" || newest.ItemsOmitted || len(newest.Items) != 20 || len(newest.Items[0].Evidence) != memberEvidenceKept+len("…") {
		t.Fatalf("newest = id %s omitted %v items %d", newest.ID, newest.ItemsOmitted, len(newest.Items))
	}
	if oldest.ID != "old" || !oldest.ItemsOmitted || len(oldest.Items) != 0 {
		t.Fatalf("oldest = id %s omitted %v items %d", oldest.ID, oldest.ItemsOmitted, len(oldest.Items))
	}

	c.limit = 64
	list = c.managers[1].ListBundles(t.Context())
	if strings.Join(list.Unavailable, ",") != "member-b:9001" || len(list.Bundles) != 0 {
		t.Fatalf("list past the bound = %+v", list)
	}
	if _, err := c.managers[2].AnswerBundles([]byte("not json"), 1<<10); err == nil {
		t.Fatal("an unreadable question was answered")
	}
}

// A single server has no peers: its list is its own collections, unnamed,
// as before clusters.
func TestASingleServerListsItsOwnCollectionsUnnamed(t *testing.T) {
	m := NewManager(t.TempDir(), nil, nil, nil, slog.New(slog.DiscardHandler))
	keepBundle(t, m, "only", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), []byte("x"))
	list := m.ListBundles(t.Context())
	if len(list.Bundles) != 1 || list.Bundles[0].Member != "" || !list.Bundles[0].Local() || list.Unavailable != nil {
		t.Fatalf("list = %+v", list)
	}
	kept, err := m.LocateBundle(t.Context(), "only")
	if err != nil || !kept.Local() || kept.Member != "" {
		t.Fatalf("locate = %+v %v", kept, err)
	}
	if _, err := m.LocateBundle(t.Context(), "none"); !errors.Is(err, ErrBundleNotFound) {
		t.Fatalf("locate of nothing = %v", err)
	}
}
