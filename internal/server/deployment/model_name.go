package deployment

import (
	"strings"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/deploy"
)

// trimServedName settles the request's public name. Left empty, the
// deployment is served under the model's name and its engine answers under
// its default (namedAfterModelMount).
func trimServedName(req *dto.DeployRequest) {
	req.ServedName = strings.TrimSpace(req.ServedName)
}

// namedAfterModelMount records in a new deployment's launch configuration
// that it has no alias, so its engine is named after the model mount rather
// than the public name (deploy.Params.EngineServedName). It is the server's
// to write: a request names the engine with served_name, and the key in
// quick_params is refused (deploy.RequestQuickParams). An edit keeps what
// the deployment stored.
func namedAfterModelMount(req *dto.DeployRequest, quick *deploy.LaunchConfig) {
	if strings.TrimSpace(req.ServedName) == "" {
		cleared := ""
		quick.ServedModelName = &cleared
	}
}
