package memberdata

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"time"
)

// Cursor is where a paged read over member-local data stands on each
// member: the position after the last item of that member a page gave,
// and the members whose items are all given (ADR 0120 decision 4.2). A
// member that is in neither, one that did not answer so far or that joined
// since, is read from its start.
type Cursor struct {
	positions map[uint64]json.RawMessage
	done      map[uint64]bool
	// fallback is where a member without a position of its own starts
	// (StartingAt), nil for its start.
	fallback json.RawMessage
}

// StartingAt is a cursor that reads every member from position: a client's
// position in one member's own terms, applied to all.
func StartingAt(position json.RawMessage) Cursor {
	c, _ := ParseCursor("")
	c.fallback = position
	return c
}

// cursorWire is a cursor as a client carries it, keyed by member id.
type cursorWire struct {
	Positions map[string]json.RawMessage `json:"p,omitempty"`
	Done      []uint64                   `json:"d,omitempty"`
	Fallback  json.RawMessage            `json:"f,omitempty"`
}

// ErrCursorInvalid: the cursor is not one a page gave.
var ErrCursorInvalid = errors.New("the cursor is not one a page gave")

// ParseCursor reads a cursor a page gave (Encode); "" is the start.
func ParseCursor(s string) (Cursor, error) {
	c := Cursor{positions: map[uint64]json.RawMessage{}, done: map[uint64]bool{}}
	if s == "" {
		return c, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(raw) > AnswerLimit {
		return Cursor{}, ErrCursorInvalid
	}
	var wire cursorWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return Cursor{}, ErrCursorInvalid
	}
	for key, position := range wire.Positions {
		id, err := strconv.ParseUint(key, 10, 64)
		if err != nil || len(position) == 0 {
			return Cursor{}, ErrCursorInvalid
		}
		c.positions[id] = position
	}
	for _, id := range wire.Done {
		c.done[id] = true
	}
	c.fallback = wire.Fallback
	return c, nil
}

// Encode is the cursor as a client carries it.
func (c Cursor) Encode() string {
	wire := cursorWire{Positions: map[string]json.RawMessage{}, Fallback: c.fallback}
	for id, position := range c.positions {
		wire.Positions[strconv.FormatUint(id, 10)] = position
	}
	for id := range c.done {
		wire.Done = append(wire.Done, id)
	}
	sort.Slice(wire.Done, func(i, j int) bool { return wire.Done[i] < wire.Done[j] })
	raw, _ := json.Marshal(wire)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// Position is where member stands, nil at its start.
func (c Cursor) Position(member uint64) json.RawMessage {
	if position, ok := c.positions[member]; ok {
		return position
	}
	return c.fallback
}

// MemberPage is one member's page: its next items in the read's order, at
// most the page's limit and within AnswerLimit for another member, and
// whether it holds more behind them.
type MemberPage[T any] struct {
	Items []T  `json:"items"`
	More  bool `json:"more,omitempty"`
	// Total counts the member's items the read selects, when the read
	// asks for it.
	Total *Total `json:"total,omitempty"`
}

// Total is a count of items, at most a bound.
type Total struct {
	N int64 `json:"n"`
	// Capped says counting stopped at the bound.
	Capped bool `json:"capped,omitempty"`
}

// Pages reads member-local data a page at a time across every member: each
// member's next items from its own position, merged in the read's order
// (ADR 0120 decision 4.2).
type Pages[T any] struct {
	Members MemberList
	// Ask is member's page of at most limit items, after its position (nil:
	// from its start).
	Ask func(ctx context.Context, m Member, after json.RawMessage, limit int) (MemberPage[T], error)
	// Before says a comes before b in the merged order.
	Before func(a, b T) bool
	// Position is where a member's next page starts after item.
	Position func(item T) (json.RawMessage, error)
	// Wait bounds each other member's page; zero is DefaultWait.
	Wait time.Duration
}

// Sourced is an item of a merged page and the member it came from.
type Sourced[T any] struct {
	Item   T
	Member Member
}

// Page is a merged page.
type Page[T any] struct {
	Coverage
	Items []Sourced[T]
	// More says some member that answered holds items behind those given.
	// A member that did not answer keeps its position in Next, so a next
	// page asked for while Partial reads it from there.
	More bool
	Next Cursor
	// Total adds up the members' totals, nil when none gave one.
	Total *Total
}

// Next reads the page after cursor, of at most limit items. A member that
// does not answer keeps its position in Next and is named in Coverage; the
// page after reads it from there.
//
// The merge takes the item that comes first among the members' next items
// until the page is full, and stops early once a member that holds more has
// had every item of its page taken: its next item, not yet read, could
// come before any of the others'.
func (p Pages[T]) Next(ctx context.Context, cursor Cursor, limit int) (Page[T], error) {
	if cursor.positions == nil {
		cursor, _ = ParseCursor("")
	}
	type state struct {
		member Member
		page   MemberPage[T]
		taken  int
	}
	gathered, err := gather(ctx, p.Members, wait(p.Wait), func(ctx context.Context, m Member) (MemberPage[T], error) {
		if cursor.done[m.ID] {
			return MemberPage[T]{}, nil
		}
		return p.Ask(ctx, m, cursor.Position(m.ID), limit)
	})
	if err != nil {
		return Page[T]{}, err
	}
	out := Page[T]{Coverage: gathered.Coverage}
	next := Cursor{positions: map[uint64]json.RawMessage{}, done: map[uint64]bool{}, fallback: cursor.fallback}
	for id, position := range cursor.positions {
		next.positions[id] = position
	}
	for id := range cursor.done {
		next.done[id] = true
	}
	members := make([]*state, 0, len(gathered.Parts))
	for _, part := range gathered.Parts {
		page := part.Value
		if len(page.Items) > limit {
			page.Items = page.Items[:limit]
			page.More = true
		}
		members = append(members, &state{member: part.Member, page: page})
		if page.Total != nil {
			if out.Total == nil {
				out.Total = &Total{}
			}
			out.Total.N += page.Total.N
			out.Total.Capped = out.Total.Capped || page.Total.Capped
		}
	}
	for len(out.Items) < limit {
		var first *state
		blocked := false
		for _, s := range members {
			if s.taken == len(s.page.Items) {
				blocked = blocked || s.page.More
				continue
			}
			if first == nil || p.Before(s.page.Items[s.taken], first.page.Items[first.taken]) {
				first = s
			}
		}
		if first == nil || blocked {
			break
		}
		out.Items = append(out.Items, Sourced[T]{Item: first.page.Items[first.taken], Member: first.member})
		first.taken++
	}
	for _, s := range members {
		if s.taken > 0 {
			position, err := p.Position(s.page.Items[s.taken-1])
			if err != nil {
				return Page[T]{}, err
			}
			next.positions[s.member.ID] = position
		}
		if s.taken < len(s.page.Items) || s.page.More {
			out.More = true
			continue
		}
		next.done[s.member.ID] = true
		delete(next.positions, s.member.ID)
	}
	out.Next = next
	return out, nil
}
