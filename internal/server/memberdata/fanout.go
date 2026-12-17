package memberdata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"
)

// AnswerLimit bounds one question to another member, and its answer, on
// the member route (/_member/ask/<module>). An answer that would be larger
// is cut by the member that gives it (FitPrefix, Collect's rounds), never
// by the route.
const AnswerLimit = 64 << 10

// Member is one member of the control-plane cluster as a read names it.
type Member struct {
	ID uint64
	// Name is how a response and the console name the member: its database
	// address, the name the cluster's status gives it, or member-<id> when
	// the address is not known.
	Name string
	// Self marks the member that serves the read.
	Self bool
}

// MemberName names a member by its database address, or by its id when the
// address is not known.
func MemberName(id uint64, address string) string {
	if address != "" {
		return address
	}
	return "member-" + strconv.FormatUint(id, 10)
}

// MemberList lists the cluster's members, this one marked Self. A single
// server answers none and no error: the read is this member's alone and
// complete. An error means a cluster member that cannot say who the others
// are; the read is then this member's alone and partial.
type MemberList func(ctx context.Context) ([]Member, error)

// Coverage is which members a read covers: it is part of every answer of a
// read over member-local data, so a member that gave nothing is never
// passed off as a member that has nothing.
type Coverage struct {
	// Partial says the answer may lack what some member holds.
	Partial bool
	// Unavailable names the members that did not answer, or did not answer
	// in full, sorted. Partial without names: the membership itself could
	// not be read, so only this member's part is in the answer.
	Unavailable []string
}

func (c *Coverage) missing(m Member) {
	c.Partial = true
	c.Unavailable = append(c.Unavailable, m.Name)
}

func (c *Coverage) sort() { sort.Strings(c.Unavailable) }

// Join is the coverage of two reads that make one answer together: partial
// when either is, each member named once.
func (c Coverage) Join(other Coverage) Coverage {
	out := Coverage{Partial: c.Partial || other.Partial}
	seen := map[string]bool{}
	for _, name := range append(append([]string(nil), c.Unavailable...), other.Unavailable...) {
		if !seen[name] {
			seen[name] = true
			out.Unavailable = append(out.Unavailable, name)
		}
	}
	out.sort()
	return out
}

// DefaultWait bounds each other member's answer: a member that is down
// costs a read this long, not the client's whole request.
const DefaultWait = 3 * time.Second

// FanOut asks every member for its part of a read over member-local data
// (ADR 0120 decision 4.2). Answer gives one member's part: the local read
// for the member marked Self, a question over the member route for the
// others. This member's own failure fails the read; another member's
// failure, or its silence past Wait, names it in Coverage.
type FanOut[T any] struct {
	Members MemberList
	Answer  func(ctx context.Context, m Member) (T, error)
	// Wait bounds each other member's answer; zero is DefaultWait.
	Wait time.Duration
}

// Part is one member's answer.
type Part[T any] struct {
	Member Member
	Value  T
}

// Gathered is every member's answer that came, this member's first, and
// which members did not answer.
type Gathered[T any] struct {
	Coverage
	Parts []Part[T]
}

// Gather asks every member at once.
func (f FanOut[T]) Gather(ctx context.Context) (Gathered[T], error) {
	return gather(ctx, f.Members, wait(f.Wait), f.Answer)
}

// gather asks every member at once, another member within bound (none when
// zero), and keeps the answers in the members' order.
func gather[T any](ctx context.Context, list MemberList, bound time.Duration, answer func(context.Context, Member) (T, error)) (Gathered[T], error) {
	members, cover := resolve(ctx, list)
	out := Gathered[T]{Coverage: cover}
	answers := make([]struct {
		value T
		err   error
	}, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		if m.Self {
			answers[i].value, answers[i].err = answer(ctx, m)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			askCtx, cancel := ctx, context.CancelFunc(func() {})
			if bound > 0 {
				askCtx, cancel = context.WithTimeout(ctx, bound)
			}
			defer cancel()
			answers[i].value, answers[i].err = answer(askCtx, m)
		}()
	}
	wg.Wait()
	for i, m := range members {
		switch {
		case answers[i].err == nil:
			out.Parts = append(out.Parts, Part[T]{Member: m, Value: answers[i].value})
		case m.Self:
			return Gathered[T]{}, answers[i].err
		default:
			out.missing(m)
		}
	}
	out.sort()
	return out, nil
}

// resolve is the members to ask, this one first. A single server, and a
// member that does not know the others, ask this member alone.
func resolve(ctx context.Context, list MemberList) ([]Member, Coverage) {
	self := []Member{{Self: true}}
	if list == nil {
		return self, Coverage{}
	}
	members, err := list(ctx)
	if err != nil {
		return self, Coverage{Partial: true}
	}
	if len(members) == 0 {
		return self, Coverage{}
	}
	out := make([]Member, 0, len(members))
	found := false
	for _, m := range members {
		if m.Self {
			if found {
				continue
			}
			found = true
			out = append([]Member{m}, out...)
			continue
		}
		out = append(out, m)
	}
	if !found {
		out = append([]Member{{Self: true}}, out...)
	}
	return out, Coverage{}
}

func wait(d time.Duration) time.Duration {
	if d <= 0 {
		return DefaultWait
	}
	return d
}

// Chunk is one round of a member's part that is asked for in rounds, each
// within AnswerLimit: the value and where the next round starts, empty
// once the part is whole.
type Chunk[T any] struct {
	Value T               `json:"value"`
	Next  json.RawMessage `json:"next,omitempty"`
}

// DefaultRounds bounds the rounds Collect asks one member for: a part
// larger than DefaultRounds * AnswerLimit (16 MiB) is not read whole, and
// the member is named as not answering in full.
const DefaultRounds = 256

// DefaultCollectWait bounds all of one member's rounds together.
const DefaultCollectWait = 15 * time.Second

// Collect reads every member's whole part in rounds and merges each round
// into the member's value (Merge). ask is one round: after is the previous
// round's Next, nil for the first. A member that stops answering midway, or
// whose part needs more than Rounds rounds, is named in Coverage and its
// rounds so far are dropped, so an answer never holds a member's part cut
// at a point the caller cannot see.
type Collect[T any] struct {
	Members MemberList
	Ask     func(ctx context.Context, m Member, after json.RawMessage) (Chunk[T], error)
	Merge   func(into *T, round T)
	// Wait bounds each round of another member; zero is DefaultWait.
	Wait time.Duration
	// Rounds bounds the rounds per member; zero is DefaultRounds.
	Rounds int
	// Total bounds all of another member's rounds; zero is
	// DefaultCollectWait.
	Total time.Duration
}

// errTooManyRounds: the member's part did not end within the bound.
var errTooManyRounds = errors.New("the member's part is larger than a read takes")

// Gather reads every member's part.
func (c Collect[T]) Gather(ctx context.Context) (Gathered[T], error) {
	rounds := c.Rounds
	if rounds <= 0 {
		rounds = DefaultRounds
	}
	total := c.Total
	if total <= 0 {
		total = DefaultCollectWait
	}
	return gather(ctx, c.Members, total, func(ctx context.Context, m Member) (T, error) {
		var whole T
		var after json.RawMessage
		for round := 0; ; round++ {
			if round == rounds {
				var zero T
				return zero, errTooManyRounds
			}
			roundCtx, cancel := ctx, context.CancelFunc(func() {})
			if !m.Self {
				roundCtx, cancel = context.WithTimeout(ctx, wait(c.Wait))
			}
			chunk, err := c.Ask(roundCtx, m, after)
			cancel()
			if err != nil {
				var zero T
				return zero, err
			}
			if round == 0 {
				whole = chunk.Value
			} else {
				c.Merge(&whole, chunk.Value)
			}
			if len(chunk.Next) == 0 {
				return whole, nil
			}
			after = chunk.Next
		}
	})
}

// FitPrefix is the longest prefix of items whose encoding fits in limit
// bytes, and that encoding: the member that answers cuts its page with it.
// encode(items[:n]) must grow with n. When not even one item fits, n is 0;
// the caller then shortens that item or answers that it cannot.
func FitPrefix[T any](items []T, limit int, encode func([]T) ([]byte, error)) (int, []byte, error) {
	raw, err := encode(items)
	if err != nil || len(raw) <= limit {
		return len(items), raw, err
	}
	// The largest n that fits lies in [0, len(items)).
	lo, hi := 0, len(items)-1
	var best []byte
	for lo < hi {
		mid := (lo + hi + 1) / 2
		raw, err := encode(items[:mid])
		if err != nil {
			return 0, nil, err
		}
		if len(raw) <= limit {
			lo, best = mid, raw
		} else {
			hi = mid - 1
		}
	}
	if best == nil {
		if best, err = encode(items[:lo]); err != nil {
			return 0, nil, err
		}
		if len(best) > limit {
			return 0, nil, fmt.Errorf("an empty answer is larger than %d bytes", limit)
		}
	}
	return lo, best, nil
}
