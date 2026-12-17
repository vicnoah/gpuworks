package app

import (
	"net/http"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/inferenceapi"
	"gpuworks.ai/gpuworks/internal/server/proxy"
)

// dataPlane is the one handler behind /v1 and the deployments' own
// addresses (/serve/<served name>/...): the model list, the key's
// information, the OpenAI compatible files and batches, and every other
// path, which is a request for a model. Each of them authenticates by API
// key itself. The model list, the key and the batches are the platform's,
// not a deployment's: on a deployment's own address they answer as on /v1
// (a client given the address as its OpenAI base URL lists models and sends
// batches as usual), and never reach the engine.
func dataPlane(models, key, batches, gateway http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if _, rest, _, ok := inferenceapi.SplitServePath(r.URL.EscapedPath()); ok && platformPath(rest) {
			u := *r.URL
			u.Path, u.RawPath = rest, ""
			r = r.Clone(r.Context())
			r.URL = &u
			path = rest
		}
		switch {
		case path == "/v1/models":
			models.ServeHTTP(w, r)
		case path == proxy.KeyPath:
			key.ServeHTTP(w, r)
		case isBatchPath(path):
			batches.ServeHTTP(w, r)
		default:
			gateway.ServeHTTP(w, r)
		}
	})
}

// platformPath reports whether a /v1 path is one the platform answers
// itself rather than a deployment.
func platformPath(path string) bool {
	return path == "/v1/models" || path == proxy.KeyPath || isBatchPath(path)
}

func isBatchPath(path string) bool {
	for _, root := range []string{"/v1/files", "/v1/batches"} {
		if path == root || strings.HasPrefix(path, root+"/") {
			return true
		}
	}
	return false
}
