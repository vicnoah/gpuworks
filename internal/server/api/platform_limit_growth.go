package api

import (
	"context"
	"net/http"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// Growth writes (ADR 0131) are refused while the whole server refuses
// growth (PlatformLimit.Growth, with Access Full); every other request is
// served then. A growth write brings a node in, hands out what brings one
// in, creates a deployment, adds replicas or cards, or places instances
// anew (a start, a restart, a retry, an eviction). The list is closed: a
// route is here because it was decided, never because of its method or its
// name, and platform_limit_growth_routes_test.go pins every write route's
// answer, so a new route is decided before it merges.
//
// Not here, and so served: waking (a sleeping replica keeps its cards and
// wakes only where they still fit), sleeping and the reducing writes
// (ADR 0091), configuration a later placement reads (routing, health
// checks, requirements, the schedule; the limiter's scheduling holder
// keeps the controller's own placements off the nodes), and every write
// that is not about nodes or instances (users, models, settings, keys).
var platformGrowthWrites = map[string]platformGrowthJudge{
	// A new deployment, and a clone, start active: every replica is placed.
	"POST /api/v1/deployments":            growthAlways,
	"POST /api/v1/deployments/{id}/clone": growthAlways,
	// A stopped deployment has no instance left; starting it places all.
	"POST /api/v1/deployments/{id}/start": growthAlways,
	// A restart retires instances and schedules them again, not promised
	// on the cards they had; so does a retry of a failed unit and an
	// eviction, which rebuilds a node's replicas elsewhere.
	"POST /api/v1/deployments/{id}/restart":     growthAlways,
	"POST /api/v1/instances/{uuid}/restart":     growthAlways,
	"POST /api/v1/deployments/{id}/units/retry": growthAlways,
	"POST /api/v1/nodes/{uuid}/evict":           growthAlways,
	// The handler compares the request with the stored deployment
	// (platformGrowthRefusal): only fewer replicas, an edit that places
	// nothing new and fewer PD units are served.
	"PUT /api/v1/deployments/{id}/replicas": growthInHandler,
	"PUT /api/v1/deployments/{id}":          growthInHandler,
	"PUT /api/v1/deployments/{id}/pd":       growthInHandler,
	// Out of service is served; schedulable again gives new work a node or
	// a card it did not have (the reducing judges, ADR 0091).
	"PUT /api/v1/nodes/{uuid}/scheduling":      growthUnlessReducing,
	"PUT /api/v1/nodes/{uuid}/gpus/scheduling": growthUnlessReducing,
	// A node row, and the clusters and cloud machines that exist to bring
	// nodes in. A resize may make a node report more cards; judging it by
	// cards would ask the cloud, which the guard does not.
	"POST /api/v1/nodes":                                        growthAlways,
	"POST /api/v1/nodes/install":                                growthAlways,
	"POST /api/v1/kube/clusters":                                growthAlways,
	"POST /api/v1/kube/clusters/{uuid}/apply":                   growthAlways,
	"POST /api/v1/slurm/clusters":                               growthAlways,
	"POST /api/v1/slurm/clusters/{uuid}/apply":                  growthUnlessDryRun,
	"POST /api/v1/providers/{id}/install":                       growthAlways,
	"POST /api/v1/providers/{id}/instances":                     growthAlways,
	"POST /api/v1/providers/{id}/instances/{externalID}/resize": growthAlways,
	// What brings a new machine in.
	"GET /install.sh":                           growthAlways,
	"GET /kube/manifest.yaml":                   growthAlways,
	"GET /slurm/setup.sh":                       growthAlways,
	"GET /api/v1/kube/clusters/{uuid}/manifest": growthAlways,
	"GET /api/v1/slurm/clusters/{uuid}/setup":   growthAlways,
	"GET /api/v1/slurm/clusters/{uuid}/script":  growthAlways,
}

// platformGrowthJudge is how a growth write is judged.
type platformGrowthJudge uint8

const (
	// growthAlways is refused whatever its body says.
	growthAlways platformGrowthJudge = iota
	// growthUnlessReducing is served when its reducing judge
	// (platformReducingWrites) says the body only reduces.
	growthUnlessReducing
	// growthUnlessDryRun is served when its body asks for a check alone
	// (dry_run: true).
	growthUnlessDryRun
	// growthInHandler is served to its handler with the refusal on the
	// request's context; the handler compares the request with what is
	// stored and refuses a growth.
	growthInHandler
)

// growthGuard answers a request while the server refuses growth: a route
// not in platformGrowthWrites goes on, and a growth write is refused with
// refusal (a 401 first for an anonymous management caller, as an
// unlimited server answers it) unless its judge serves it.
func (a *apiHandlers) growthGuard(w http.ResponseWriter, r *http.Request, pattern string, refusal *messages.ProductError, next http.Handler) {
	key := r.Method + " " + pattern
	judge, growth := platformGrowthWrites[key]
	if !growth {
		next.ServeHTTP(w, r)
		return
	}
	if strings.HasPrefix(pattern, "/api/v1/") {
		if _, err := a.authenticateIdentity(r); err != nil {
			a.writeManagementAuthError(w, err)
			return
		}
	}
	served := false
	switch judge {
	case growthUnlessReducing:
		r, served = servedAsReducing(r, key, refusal)
	case growthUnlessDryRun:
		r, served = servedByBody(r, judgeDryRun)
	case growthInHandler:
		if _, judged := platformReducingWrites[key]; judged {
			// The replica count: judged as the reducing write it is
			// under any limit (ADR 0091 decision 3).
			r, served = servedAsReducing(r, key, refusal)
		} else {
			r, served = r.WithContext(context.WithValue(r.Context(), platformGrowthKey{}, refusal)), true
		}
	}
	if served {
		next.ServeHTTP(w, r)
		return
	}
	writeErr(w, http.StatusForbidden, refusal)
}

// judgeDryRun: a Slurm apply's body asks for the check alone (dry_run:
// true), read as its handler reads it.
func judgeDryRun(body []byte) bool {
	var req dto.SlurmApplyRequest
	return decodeJudged(body, &req) && req.DryRun != nil && *req.DryRun
}

type platformGrowthKey struct{}

// platformGrowthRefusal is the refusal of the growth limit under which this
// request reached its handler (growthInHandler): the handler refuses with it
// a request that would grow what is stored. Nil when growth was not refused.
func platformGrowthRefusal(ctx context.Context) *messages.ProductError {
	refusal, _ := ctx.Value(platformGrowthKey{}).(*messages.ProductError)
	return refusal
}
