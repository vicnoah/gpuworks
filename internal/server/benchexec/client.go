package benchexec

import (
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
	benchmeta "gpuworks.ai/gpuworks/pkg/bench"
	"gpuworks.ai/gpuworks/pkg/bench/loadgen"
)

// httpClient protects server-origin external load just like probes. The one
// internal exception is the configured self gateway of a persisted managed
// target. An external URL can never opt into that exception. It also says
// whether the run's answers come from this server's own gateway.
func (e *Executor) httpClient(run *store.BenchmarkRun) (*http.Client, bool) {
	// Supplying the guarded transport must not remove the per-request bound;
	// benchrun replaces this default with the run's configured timeout.
	client := &http.Client{Transport: e.d.Transport(), Timeout: benchmeta.DefaultRequestTimeoutSeconds * time.Second}
	if !e.managedGateway(run) {
		return client, false
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	client.Transport = transport
	// The self gateway has no redirects; following one would extend this
	// narrow trust decision to an arbitrary destination.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client, true
}

func (e *Executor) managedGateway(run *store.BenchmarkRun) bool {
	if run.TargetKind != "instance" || run.DeploymentID == 0 || run.InstanceUUID == "" || run.LoadOrigin != "server" || e.d.Store == nil || e.d.LoopbackURL == nil {
		return false
	}
	loopback := strings.TrimRight(strings.TrimSpace(e.d.LoopbackURL()), "/")
	parsed, err := url.Parse(loopback)
	if err != nil || parsed.User != nil || parsed.Scheme != "http" || !net.ParseIP(parsed.Hostname()).IsLoopback() || run.BaseURL != loopback+"/api/v1/playground" {
		return false
	}
	instance, err := e.d.Store.InstanceByUUID(run.InstanceUUID)
	if err != nil || instance.DeploymentID != run.DeploymentID {
		return false
	}
	deployment, err := e.d.Store.GetDeployment(run.DeploymentID)
	return err == nil && deployment.ServedName == run.Model
}

// RequestHeader is what every request of a run sends besides its key: the
// priority class it asks the gateway for, if any, and, only to this server's
// own gateway, that it is this run's, so the gateway records it as an
// evaluation's. An external endpoint is not told the run.
func RequestHeader(runID uint, class string, ownGateway bool) http.Header {
	header := http.Header{}
	if ownGateway {
		header.Set(loadgen.BenchmarkRunHeader, strconv.FormatUint(uint64(runID), 10))
	}
	if class != "" {
		header.Set(loadgen.PriorityClassHeader, class)
	}
	if len(header) == 0 {
		return nil
	}
	return header
}
