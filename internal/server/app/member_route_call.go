//go:build linux && dqlite

package app

import "context"

// memberCall is the kind of call a request on the member route is: a
// member's own call (a question to a module, a probe of the route) or a
// client request another member forwarded. The two are authorized apart
// (docs/adr/0109-member-serving-state.md, decision 5): the member
// certificate proves only which member the hop came from, and gives a
// forwarded client none of that member's rights.
type memberCall int

const (
	memberCallUnknown memberCall = iota
	memberCallOwn
	memberCallForwarded
)

type memberCallKey struct{}

func withMemberCall(ctx context.Context, kind memberCall) context.Context {
	return context.WithValue(ctx, memberCallKey{}, kind)
}

// memberCallOf is the kind the member route decided for this request;
// memberCallUnknown when it did not decide one.
func memberCallOf(ctx context.Context) memberCall {
	kind, _ := ctx.Value(memberCallKey{}).(memberCall)
	return kind
}
