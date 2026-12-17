package proxy

import (
	"context"
	"net/http"

	"gpuworks.ai/gpuworks/internal/server/inferenceapi"
)

// An auxiliary route (inferenceapi.AuxiliaryRoute: /v1/tokenize and
// /v1/detokenize) is chosen by the request's model (or, on a deployment's
// own address, the served name its path names: addressed) and goes the way any /v1
// request does — the same replica pick, sleep and 503 answers, model rewrite
// and retries — but to the engine path the table names, and, like a probe
// (probe.go), it is not traffic: nothing accounts it, it is not in the
// in-flight table, it leaves no request record and does not move the
// deployment's last request time. A deployment can close the routes
// (store.Deployment.TokenizeDisabled); the route table carries the switch, so
// the check costs no store read. The playground serves the same routes
// (servePlaygroundAuxiliary).

func (p *Proxy) serveAuxiliary(w http.ResponseWriter, r *http.Request, route inferenceapi.AuxiliaryRoute, addressed string) {
	if !auxiliaryMethodAllowed(w, r, route) {
		return
	}
	modelName, cleanup, err := addressed, func() {}, error(nil)
	if addressed == "" {
		modelName, cleanup, err = extractModel(r, p.maxBodyBytes)
	}
	defer cleanup()
	if err != nil {
		writeRefusal(w, r, requestRefusal(err))
		return
	}
	if modelName == "" {
		writeAPIError(w, r, ErrorModelRequired, nil)
		return
	}
	dep, tgt, rejection, _ := p.selectForRequest(r.Context(), modelName, p.affinityKey(modelName, r))
	if rejection != nil {
		writeRefusal(w, r, rejection)
		return
	}
	p.forwardAuxiliary(w, r, route, modelName, dep.ID, dep.TokenizeDisabled, tgt)
}

// servePlaygroundAuxiliary is serveAuxiliary on the playground, which has read
// the model already. The routes are in no deployment's contract, so the
// playground's contract check does not see them; a server-origin evaluation
// asks for the engine's tokenizer here (benchexec). Like every playground
// request, it may pin an instance (instanceHeader).
func (p *Proxy) servePlaygroundAuxiliary(w http.ResponseWriter, r *http.Request, route inferenceapi.AuxiliaryRoute, modelName string) {
	if !auxiliaryMethodAllowed(w, r, route) {
		return
	}
	if modelName == "" {
		writeAPIError(w, r, ErrorModelRequired, nil)
		return
	}
	dep, tgt, pinned, rejection, _ := p.pinnedTarget(r, modelName)
	if !pinned {
		dep, tgt, rejection, _ = p.selectForRequest(r.Context(), modelName, p.affinityKey(modelName, r))
	}
	if rejection != nil {
		writeRefusal(w, r, rejection)
		return
	}
	p.forwardAuxiliary(w, r, route, modelName, dep.ID, dep.TokenizeDisabled, tgt)
}

func auxiliaryMethodAllowed(w http.ResponseWriter, r *http.Request, route inferenceapi.AuxiliaryRoute) bool {
	if r.Method == route.Method {
		return true
	}
	w.Header().Set("Allow", route.Method)
	writeAPIError(w, r, ErrorMethodNotAllowed, map[string]any{"path": route.Path, "method": route.Method})
	return false
}

// forwardAuxiliary sends an auxiliary request to the replica chosen for it,
// unless the deployment closed the routes. It takes the two facts it needs
// about the deployment rather than its row.
func (p *Proxy) forwardAuxiliary(w http.ResponseWriter, r *http.Request, route inferenceapi.AuxiliaryRoute, modelName string, deploymentID uint, tokenizeDisabled bool, tgt target) {
	if tokenizeDisabled {
		p.releaseTarget(tgt)
		writeAPIError(w, r, ErrorTokenizeDisabled, map[string]any{"model": modelName, "method": r.Method, "path": route.Path})
		return
	}
	tgt.upstreamPath = route.Upstream
	r = r.WithContext(context.WithValue(r.Context(), probeKey, &probeTrace{}))
	p.serveSelectedTarget(w, r, modelName, tgt, deploymentID)
}
