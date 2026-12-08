package conn

import (
	"errors"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// A server that refuses a connect for a state that ends by itself (it is
// starting, its business is closed, a member cannot reach the leader, it is
// stopping) says when to come back: a 503 or 429 with Retry-After, the
// refusal header (proto.RefusalHeader), or both. The agent connects again
// after that instead of after its backoff, which by then may have grown to
// 30 s and made the agent miss the moment the control plane opened by as
// much. The wait is the server's Retry-After (2 s for a refusal code that
// came without one, from a server older than Retry-After), held to at least
// retryLaterFloor (a Retry-After of 0 or a date gone by) and at most
// retryLaterCeiling, plus up to half of that at random, so a fleet refused
// at once does not come back in lockstep. The ceiling also overrides a rate
// limiter in between that asks for minutes: no control-plane path answers
// an agent's connect with 429 today, and an agent that waits a minute
// misses the control plane's return by as much.
//
// Network and TLS errors, an answer without either header, a 4xx such as an
// authentication refusal, and a refusal code of a state an operator has to
// end (proto.RefusalPersists) keep the caller's backoff: nothing there says
// the state will pass.
const (
	retryLaterFloor   = 1 * time.Second
	retryLaterCeiling = 10 * time.Second
	// retryLaterSpread is the share of the wait added at random, 1/n.
	retryLaterSpread = 2
)

// RetryLaterError is a connect the server refused with an answer that says to
// come back later.
type RetryLaterError struct {
	Status int
	// After is the server's Retry-After, or proto.ConnectRetryAfterSeconds
	// for a refusal code that came without one.
	After time.Duration
	// Refusal is the refusal header's code; "" when it gave none.
	Refusal string
	err     error
}

func (e *RetryLaterError) Error() string { return e.err.Error() }
func (e *RetryLaterError) Unwrap() error { return e.err }

// AnsweredRefusalError is a connect the control plane answered and refused
// without saying when to come back: an authentication refusal or another 4xx,
// a refusal code of a state an operator has to end, or a 5xx that carries
// Retry-After or a refusal code yet is not a come-back-later answer. Unlike
// a connect that got no answer, it says the control plane is there and
// refused this agent, so the caller keeps its full backoff.
type AnsweredRefusalError struct {
	Status int
	// Refusal is the refusal header's code; "" when it gave none.
	Refusal string
	err     error
}

func (e *AnsweredRefusalError) Error() string { return e.err.Error() }
func (e *AnsweredRefusalError) Unwrap() error { return e.err }

// ControlPlaneAnswered reports whether err is a connect the control plane
// answered and refused (AnsweredRefusalError, or a come-back-later
// RetryLaterError). A connect that got no HTTP answer (refused, reset,
// timed out, a TLS failure) or a 5xx with neither Retry-After nor a refusal
// code (an entry layer's own answer while it has no member to send to) is
// not one: the control plane did not say anything.
func ControlPlaneAnswered(err error) bool {
	var refused *AnsweredRefusalError
	var later *RetryLaterError
	return errors.As(err, &refused) || errors.As(err, &later)
}

// retryLaterOf is err, the failure of a connect answered with resp, marked
// as a refusal to come back later when resp says so, or as a refusal the
// control plane answered (AnsweredRefusalError) when it said something
// else. now reads a Retry-After given as a date.
func retryLaterOf(resp *http.Response, err error, now time.Time) error {
	if resp == nil || err == nil {
		return err
	}
	after, hasAfter := parseRetryAfter(resp.Header.Get("Retry-After"), now)
	refusal := strings.TrimSpace(resp.Header.Get(proto.RefusalHeader))
	if resp.StatusCode >= 500 && !hasAfter && refusal == "" {
		return err // an entry layer's own answer: nothing from the control plane
	}
	laterStatus := resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusTooManyRequests
	if !laterStatus || (!hasAfter && refusal == "") || proto.RefusalPersists(refusal) {
		return &AnsweredRefusalError{Status: resp.StatusCode, Refusal: safeRefusalCode(refusal), err: err}
	}
	if !hasAfter {
		after = proto.ConnectRetryAfterSeconds * time.Second
	}
	return &RetryLaterError{Status: resp.StatusCode, After: after, Refusal: safeRefusalCode(refusal), err: err}
}

// safeRefusalCode is a refusal code fit for the agent's log: the server's
// codes are short lower-case words, and anything else (a proxy's text) is
// "other".
func safeRefusalCode(raw string) string {
	if raw == "" {
		return ""
	}
	if len(raw) > 64 {
		return "other"
	}
	for _, r := range raw {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return "other"
		}
	}
	return raw
}

// parseRetryAfter reads a Retry-After of delay seconds or an HTTP date; ok is
// false when there is none or it cannot be read.
func parseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds < 0 {
			return 0, false
		}
		// Anything past the ceiling waits the ceiling; this only keeps
		// the multiplication from overflowing.
		return time.Duration(min(seconds, int64(retryLaterCeiling/time.Second)+1)) * time.Second, true
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(at.Sub(now), 0), true
	}
	return 0, false
}

// RetryLaterDelay is how long to wait before connecting again after err, when
// the server refused the connect to come back later; ok is false for any
// other failure, which keeps the caller's backoff.
func RetryLaterDelay(err error) (time.Duration, bool) {
	return retryLaterDelay(err, rand.Int64N)
}

func retryLaterDelay(err error, random func(int64) int64) (time.Duration, bool) {
	var later *RetryLaterError
	if !errors.As(err, &later) {
		return 0, false
	}
	d := min(max(later.After, retryLaterFloor), retryLaterCeiling)
	return d + time.Duration(random(int64(d)/retryLaterSpread+1)), true
}
