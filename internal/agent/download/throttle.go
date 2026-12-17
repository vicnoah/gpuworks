package download

import (
	"net/http"
	"time"

	"gpuworks.ai/gpuworks/pkg/modelrepo"
)

// Throttled reports whether the server answered "slow down" (Answer.Throttled).
func (e *StatusError) Throttled() bool { return modelrepo.Throttles(e.Code) }

// statusError is the error for a response whose status cannot be the file.
// A throttled answer carries the wait it names.
func statusError(resp *http.Response, detail string) *StatusError {
	e := &StatusError{Code: resp.StatusCode, Detail: detail}
	if e.Throttled() {
		// The rule model repository listings follow too.
		e.RetryAfter = modelrepo.ThrottleWait(resp.Header, time.Now())
	}
	return e
}
