package app

import (
	"context"
	"io"

	"gpuworks.ai/gpuworks/internal/server/diagnostics"
	"gpuworks.ai/gpuworks/internal/server/memberdata"
)

// memberBundlesModule is the name the member route asks a member's
// diagnostics collections by (/_member/ask/diagnostics). It is the
// server's own, answered before any extension module of the same name.
const memberBundlesModule = "diagnostics"

// memberBundles reaches the diagnostics collections the other members of a
// control-plane cluster keep, over the member route (ADR 0120 decision 3):
// a question for the list, a stream for an archive. local is this member's
// manager, which answers the other members' questions.
type memberBundles struct {
	app   *App
	local *diagnostics.Manager
}

// memberBundles is this generation's, made on first use.
func (a *App) memberBundles() *memberBundles {
	if a.bundles == nil {
		a.bundles = &memberBundles{app: a}
	}
	return a.bundles
}

// Members are the members the route knows, this one marked Self.
func (p *memberBundles) Members(ctx context.Context) ([]memberdata.Member, error) {
	return p.app.routeMembers(ctx)
}

// AskBundles asks member's diagnostics over the member route.
func (p *memberBundles) AskBundles(ctx context.Context, member memberdata.Member, question []byte) ([]byte, error) {
	return p.app.askMember(ctx, member.ID, memberBundlesModule, question)
}

// OpenBundle streams member's archive over the member route.
func (p *memberBundles) OpenBundle(ctx context.Context, member memberdata.Member, id string) (io.ReadCloser, int64, error) {
	return p.app.streamMemberBundle(ctx, member.ID, id)
}
