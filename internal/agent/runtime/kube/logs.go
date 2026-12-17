package kube

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/agent/runtime/kube/kubeapi"
)

// Logs implements runtime.Driver.
func (d *Driver) Logs(ctx context.Context, id string, follow bool, tail int) (io.ReadCloser, error) {
	return d.podLog(ctx, id, logQuery(follow, tail, false, time.Time{}))
}

// StampedLogs implements runtime.StampedLogReader: the kubelet's time of each
// line (timestamps=true), from since on (sinceTime, whole seconds, so since
// is rounded down).
func (d *Driver) StampedLogs(ctx context.Context, id string, follow bool, tail int, since time.Time) (io.ReadCloser, error) {
	return d.podLog(ctx, id, logQuery(follow, tail, true, since))
}

// podLog opens the pod's log. A pod the API server answers it does not know
// (404) is runtime.ErrContainerNotFound, the API's answer wrapped with it.
func (d *Driver) podLog(ctx context.Context, id string, q url.Values) (io.ReadCloser, error) {
	rc, err := d.o.API.Stream(ctx, kubeapi.PodPath(d.o.Namespace, id)+"/log?"+q.Encode())
	if kubeapi.IsNotFound(err) {
		return nil, fmt.Errorf("pod %s log: %w: %w", id, runtime.ErrContainerNotFound, err)
	}
	return rc, err
}

func logQuery(follow bool, tail int, stamped bool, since time.Time) url.Values {
	q := url.Values{"container": {ContainerName}}
	if follow {
		q.Set("follow", "true")
	}
	if tail > 0 {
		q.Set("tailLines", strconv.Itoa(tail))
	}
	if stamped {
		q.Set("timestamps", "true")
	}
	if !since.IsZero() {
		q.Set("sinceTime", since.UTC().Truncate(time.Second).Format(time.RFC3339))
	}
	return q
}
