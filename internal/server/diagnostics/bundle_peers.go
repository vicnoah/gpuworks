package diagnostics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/memberdata"
)

// On a control-plane cluster each member keeps the collections it made
// (ADR 0120 decision 3, docs/adr/0120-member-local-data-in-a-cluster.md):
// they are not copied to the others. The list asks every member for its own
// and names, with each collection, the member that keeps it; a member that
// does not answer is named apart, so a list never passes off what it could
// not read as nothing. A download is streamed from the member that keeps
// the collection.

// BundlePeers reaches the collections the other members of a control-plane
// cluster keep. app wires it over the member route; a single server has
// none.
type BundlePeers interface {
	// Members are the cluster's members as this one knows them, itself
	// included (Self): memberdata.MemberList.
	Members(ctx context.Context) ([]memberdata.Member, error)
	// AskBundles asks member what AnswerBundles answers there to question.
	AskBundles(ctx context.Context, member memberdata.Member, question []byte) ([]byte, error)
	// OpenBundle streams the archive of member's ready collection id; size
	// is its length, -1 when the member did not say. ErrBundleNotFound: the
	// member answered that it keeps no such collection ready.
	OpenBundle(ctx context.Context, member memberdata.Member, id string) (body io.ReadCloser, size int64, err error)
}

// SetBundlePeers makes the list and the downloads cover the collections the
// other members keep.
func (m *Manager) SetBundlePeers(p BundlePeers) { m.peers = p }

// memberBundleAsk bounds each member's answer to a list: a member that is
// down costs the list this long, not the client's whole request.
var memberBundleAsk = memberdata.DefaultWait

// MemberName is how a list names a member: its database address, the name
// the cluster's status and console give it.
func MemberName(member ClusterMember) string {
	return memberdata.MemberName(member.ID, member.Address)
}

// KeptBundle is a collection and the member that keeps it.
type KeptBundle struct {
	Bundle
	// Member names the member that keeps it (memberdata.Member.Name);
	// empty on a single server.
	Member string
	// ItemsOmitted says the member left the collection's items out of its
	// answer to fit the member route's bound; the collection itself is
	// whole. Only another member's collection in a list can be so.
	ItemsOmitted bool
	// member is the member that keeps it, for a download.
	member memberdata.Member
}

// Local says this member keeps the collection.
func (k KeptBundle) Local() bool { return k.member.Self }

// BundleListing is every member's collections, newest first, and the
// members that did not answer.
type BundleListing struct {
	Bundles []KeptBundle
	// Coverage names the members that gave no answer, sorted; their
	// collections are not in Bundles.
	memberdata.Coverage
}

// ErrBundleNotFound: no member that answered keeps the collection.
var ErrBundleNotFound = errors.New("no such diagnostics collection")

// BundleMemberUnavailableError is a collection that no member that answered
// keeps, or that the member keeping it could not stream: it may be kept on
// Members, which gave no answer.
type BundleMemberUnavailableError struct {
	Members []string
	Err     error
}

func (e *BundleMemberUnavailableError) Error() string {
	return fmt.Sprintf("member %s did not answer: %v", strings.Join(e.Members, ", "), e.Err)
}
func (e *BundleMemberUnavailableError) Unwrap() error { return e.Err }

// errNoAnswer stands for the answer of a member that gave none, in the
// error that names it.
var errNoAnswer = errors.New("the member did not answer")

// ListBundles lists every member's collections. Without peers it lists
// this member's alone, unnamed.
func (m *Manager) ListBundles(ctx context.Context) BundleListing {
	gathered, err := m.askMembers(ctx, memberBundleQuestion{})
	if err != nil {
		// Only this member's own answer fails the read, and it cannot.
		return BundleListing{}
	}
	out := BundleListing{Coverage: gathered.Coverage}
	for _, part := range gathered.Parts {
		for _, b := range part.Value.Bundles {
			out.Bundles = append(out.Bundles, KeptBundle{Bundle: b, Member: part.Member.Name, ItemsOmitted: part.Value.omitted[b.ID], member: part.Member})
		}
	}
	if out.Bundles == nil {
		out.Bundles = []KeptBundle{}
	}
	sort.SliceStable(out.Bundles, func(i, j int) bool { return out.Bundles[i].CreatedAt.After(out.Bundles[j].CreatedAt) })
	return out
}

// LocateBundle finds the collection id: here, or on the member that keeps
// it. One that no answering member keeps is ErrBundleNotFound when every
// member answered, and a *BundleMemberUnavailableError naming those that
// did not otherwise.
func (m *Manager) LocateBundle(ctx context.Context, id string) (KeptBundle, error) {
	if !validID(id) {
		return KeptBundle{}, ErrBundleNotFound
	}
	if b, ok := m.Bundle(id); ok {
		return KeptBundle{Bundle: b, Member: m.selfName(ctx), member: memberdata.Member{Self: true}}, nil
	}
	gathered, err := m.askMembers(ctx, memberBundleQuestion{Bundle: id})
	if err != nil {
		return KeptBundle{}, ErrBundleNotFound
	}
	for _, part := range gathered.Parts {
		for _, b := range part.Value.Bundles {
			if b.ID == id {
				return KeptBundle{Bundle: b, Member: part.Member.Name, ItemsOmitted: part.Value.omitted[b.ID], member: part.Member}, nil
			}
		}
	}
	if len(gathered.Unavailable) > 0 {
		return KeptBundle{}, &BundleMemberUnavailableError{Members: gathered.Unavailable, Err: errNoAnswer}
	}
	return KeptBundle{}, ErrBundleNotFound
}

// OpenKeptBundle streams the archive of a ready collection another member
// keeps (LocateBundle). One the member no longer keeps is ErrBundleNotFound;
// a member that cannot stream it is a *BundleMemberUnavailableError naming
// it.
func (m *Manager) OpenKeptBundle(ctx context.Context, kept KeptBundle) (io.ReadCloser, int64, error) {
	if kept.Local() || m.peers == nil {
		return nil, 0, errors.New("the collection is not kept on another member")
	}
	body, size, err := m.peers.OpenBundle(ctx, kept.member, kept.ID)
	if errors.Is(err, ErrBundleNotFound) {
		return nil, 0, ErrBundleNotFound
	}
	if err != nil {
		return nil, 0, &BundleMemberUnavailableError{Members: []string{kept.Member}, Err: err}
	}
	return body, size, nil
}

// askMembers asks every member what it keeps (memberdata.FanOut): this
// member's own collections read here, the others' over the member route,
// each within memberBundleAsk.
func (m *Manager) askMembers(ctx context.Context, q memberBundleQuestion) (memberdata.Gathered[memberBundles], error) {
	var members memberdata.MemberList
	if m.peers != nil {
		members = func(ctx context.Context) ([]memberdata.Member, error) {
			list, err := m.peers.Members(ctx)
			if err != nil {
				m.log.Warn("diagnostics collections: the cluster membership is not known; listing this member's alone", "err", err)
			}
			return list, err
		}
	}
	question, err := json.Marshal(q)
	if err != nil {
		return memberdata.Gathered[memberBundles]{}, err
	}
	return memberdata.FanOut[memberBundles]{
		Members: members,
		Wait:    memberBundleAsk,
		Answer: func(ctx context.Context, member memberdata.Member) (memberBundles, error) {
			if member.Self {
				return m.ownBundles(q), nil
			}
			raw, err := m.peers.AskBundles(ctx, member, question)
			if err != nil {
				return memberBundles{}, err
			}
			return decodeMemberBundles(raw)
		},
	}.Gather(ctx)
}

// selfName is this member's name in a list: empty on a single server or
// when the membership is not known.
func (m *Manager) selfName(ctx context.Context) string {
	if m.peers == nil {
		return ""
	}
	members, err := m.peers.Members(ctx)
	if err != nil {
		return ""
	}
	for _, member := range members {
		if member.Self {
			return member.Name
		}
	}
	return ""
}

// ownBundles is this member's answer to q, whole.
func (m *Manager) ownBundles(q memberBundleQuestion) memberBundles {
	if q.Bundle == "" {
		return memberBundles{Bundles: m.Bundles()}
	}
	if b, ok := m.Bundle(q.Bundle); ok {
		return memberBundles{Bundles: []Bundle{b}}
	}
	return memberBundles{}
}

// memberBundleQuestion is what one member asks another: every collection it
// keeps, or the one named Bundle.
type memberBundleQuestion struct {
	Bundle string `json:"bundle,omitempty"`
}

// memberBundleWire is a member's answer: the collections it keeps, newest
// first, and the ids of those whose items it left out to fit the bound.
type memberBundleWire struct {
	Bundles      []Bundle `json:"bundles"`
	ItemsOmitted []string `json:"items_omitted,omitempty"`
}

type memberBundles struct {
	Bundles []Bundle
	omitted map[string]bool
}

func decodeMemberBundles(raw []byte) (memberBundles, error) {
	var wire memberBundleWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return memberBundles{}, fmt.Errorf("the member's list of collections is not readable: %w", err)
	}
	out := memberBundles{Bundles: wire.Bundles, omitted: map[string]bool{}}
	for _, id := range wire.ItemsOmitted {
		out.omitted[id] = true
	}
	return out, nil
}

// memberEvidenceKept is how much of an item's evidence an answer keeps when
// the whole does not fit.
const memberEvidenceKept = 256

// AnswerBundles answers another member's question (AskBundles) with the
// collections this member keeps, in at most limit bytes. What does not fit
// is cut in steps, the collections themselves never: first each item's
// evidence to its start, then the items of the oldest collections, which
// the answer names. An answer that still does not fit is an error, and the
// asking member names this one as not answering.
func (m *Manager) AnswerBundles(question []byte, limit int) ([]byte, error) {
	var q memberBundleQuestion
	if err := json.Unmarshal(question, &q); err != nil {
		return nil, fmt.Errorf("the question about collections is not readable: %w", err)
	}
	wire := memberBundleWire{Bundles: []Bundle{}}
	if q.Bundle != "" {
		if b, ok := m.Bundle(q.Bundle); ok {
			wire.Bundles = append(wire.Bundles, b)
		}
	} else {
		wire.Bundles = m.Bundles()
	}
	raw, err := json.Marshal(wire)
	if err != nil || len(raw) <= limit {
		return raw, err
	}
	for i := range wire.Bundles {
		items := make([]BundleItem, len(wire.Bundles[i].Items))
		for j, it := range wire.Bundles[i].Items {
			if len(it.Evidence) > memberEvidenceKept {
				it.Evidence = strings.ToValidUTF8(it.Evidence[:memberEvidenceKept], "") + "…"
			}
			items[j] = it
		}
		wire.Bundles[i].Items = items
	}
	for i := len(wire.Bundles); ; i-- {
		raw, err = json.Marshal(wire)
		if err != nil || len(raw) <= limit {
			return raw, err
		}
		if i == 0 {
			return nil, fmt.Errorf("the list of collections is larger than %d bytes", limit)
		}
		wire.Bundles[i-1].Items = []BundleItem{}
		wire.ItemsOmitted = append(wire.ItemsOmitted, wire.Bundles[i-1].ID)
	}
}
