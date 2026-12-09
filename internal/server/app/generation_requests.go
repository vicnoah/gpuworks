//go:build linux && dqlite

package app

import (
	"net/http"
	"time"

	"gpuworks.ai/gpuworks/internal/server/requestdrain"
)

// generationRequestDrain bounds how long requests a business generation
// admitted may still run once it is withdrawn: the same as the process
// stop's request drain (ADR 0112), whatever the storage tier (ADR 0109
// decision 9, GWKS-801).
const generationRequestDrain = 5 * time.Second

// newGenerationRequests is the request set of one business generation. Its
// sessions are the agent's session and any upgraded connection (a
// terminal); the generation ends them after the drain. A request it refuses,
// or cuts before its response began, is answered as a closed member answers:
// the refusal code generation_changed and a retryable not-ready answer.
func newGenerationRequests(refusals *businessRefusals) *requestdrain.Set {
	return requestdrain.New(sessionRequest, func(w http.ResponseWriter, r *http.Request) {
		if refusals != nil {
			refusals.mark(w, r, refusalGenerationChanged)
		} else {
			w.Header().Set(businessRefusalHeader, refusalGenerationChanged)
		}
		answerNotReady(w)
	})
}

// sessionRequest is a request that holds a connection for a session rather
// than one that finishes on its own.
func sessionRequest(r *http.Request) bool {
	return r.URL.Path == agentConnectPath || r.Header.Get("Upgrade") != ""
}
