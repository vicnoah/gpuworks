package download

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"gpuworks.ai/gpuworks/pkg/modelrepo"
)

// This file is the one place the agent decides whether a failed HTTP
// request is worth asking the same address again. Every fetch path (model
// listings and files, image archives) asks Retryable or AnswerOf; none reads
// a status error's code to decide that itself, which the
// download_status_classifiers_outside_download budget holds at zero. A new
// request path whose error carries a status implements StatusAnswer and is
// classified like the others without another list of codes.

// StatusAnswer is an error that is a server's HTTP answer: a status that is
// not what was asked for. This package's StatusError (a file transfer) and
// modelrepo.StatusError (a listing or a resolve) implement it.
type StatusAnswer interface {
	error
	HTTPStatus() int
	// NamedWait is the wait a throttled answer named; zero when it named
	// none.
	NamedWait() time.Duration
}

// HTTPStatus is the status the server answered.
func (e *StatusError) HTTPStatus() int { return e.Code }

// NamedWait is the wait a throttled answer named.
func (e *StatusError) NamedWait() time.Duration { return e.RetryAfter }

// Answer is the HTTP answer a failure carries.
type Answer struct {
	Code int
	// Wait is what a throttled answer asked the client to wait; zero when
	// it asked nothing or did not throttle.
	Wait time.Duration
}

// AnswerOf is the HTTP answer err carries, when it carries one.
func AnswerOf(err error) (Answer, bool) {
	var status StatusAnswer
	if !errors.As(err, &status) {
		return Answer{}, false
	}
	a := Answer{Code: status.HTTPStatus()}
	if a.Throttled() {
		a.Wait = status.NamedWait()
	}
	return a, true
}

// OwnAnswerOf is the HTTP answer err itself is, without looking at the
// errors it wraps. A caller that reduces a failure of several sources to one
// cause walks the wrapped errors itself and asks each one this, so that a
// group of different answers stays a group rather than becoming its first
// member's.
func OwnAnswerOf(err error) (Answer, bool) {
	status, ok := err.(StatusAnswer)
	if !ok {
		return Answer{}, false
	}
	a := Answer{Code: status.HTTPStatus()}
	if a.Throttled() {
		a.Wait = status.NamedWait()
	}
	return a, true
}

// Throttled reports whether the server answered "slow down" rather than that
// it cannot serve the request: 429, or 503, the same two statuses an image
// pull waits out (runtime/udocker/native). The answer is about the moment,
// not the address.
func (a Answer) Throttled() bool { return modelrepo.Throttles(a.Code) }

// Transient reports whether the server cannot answer now but may shortly,
// so asking the same address again can help: a request timeout, throttling,
// or a server or gateway error (500, 502, 503, 504; a member that forwards a
// file answers 502 or 503 while the member holding it is unreachable). Any
// other status is the server's word on the request (no login, no such file,
// a bad range) and asking again cannot change it.
func (a Answer) Transient() bool {
	if a.Throttled() {
		return true
	}
	switch a.Code {
	case http.StatusRequestTimeout, http.StatusInternalServerError, http.StatusBadGateway, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// Retryable reports whether a request that failed with err may succeed if
// it is asked of the same address again, and how long the server asked to
// wait first (zero when it did not say). A transient HTTP answer is
// retryable, as is a failure that clearly came from the HTTP transport and
// may pass on its own; a cancellation, any other HTTP answer, and
// validation or filesystem errors are not.
func Retryable(err error) (wait time.Duration, ok bool) {
	if err == nil || errors.Is(err, context.Canceled) {
		return 0, false
	}
	if a, isAnswer := AnswerOf(err); isAnswer {
		return a.Wait, a.Transient()
	}
	return 0, transportFailure(err)
}

func transportFailure(err error) bool {
	// The caller checks its own context first, so a deadline here is an
	// HTTP-client or stall timeout, not the end of the task.
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	for _, errno := range []syscall.Errno{syscall.ECONNRESET, syscall.ECONNABORTED, syscall.ECONNREFUSED, syscall.EPIPE} {
		if errors.Is(err, errno) {
			return true
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && (netErr.Timeout() || netErr.Temporary()) { //nolint:staticcheck // SA1019: preserve retries for temporary errors from legacy download transports.
		return true
	}
	// External text: Go's net/http transport reports these HTTP/1 and
	// bundled HTTP/2 failures with unexported error types ("http: server
	// closed idle connection", http2GoAwayError, http2StreamError), so their
	// text is the only handle. This is the adapter that runs the requests;
	// keep the list deliberately narrow.
	message := strings.ToLower(err.Error())
	for _, marker := range []string{
		"connection reset by peer",
		"server closed idle connection",
		"tls handshake timeout",
		"http2: server sent goaway",
		"stream error: stream id",
	} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}
