//go:build linux && dqlite

package app

import (
	"errors"
	"io"
	"syscall"
)

// reachFailure is the kind of a failed probe of the leader's route (ADR 0106
// decision 6). A refused probe got a negative answer from the network: the
// leader's host is there but no process takes the connection, as when the
// leader process was killed and an election is under way. Any other failure
// (no answer within the timeout, a failure on this member's own side before
// the dial, the leader's 403) says nothing about an election.
type reachFailure int

const (
	reachNotFailed reachFailure = iota
	reachRefused
	reachOtherFailure
)

// reachFailureOf classifies the error of a probe that got no HTTP answer. It
// is refused only when the peer's end of the network answered no: the
// connection refused or reset, or closed (during the TLS handshake or before
// the HTTP answer). A TLS alert is an answer from a live leader process that
// turns this member away, like its 403, and is another failure; so are a
// timeout, a cancelled probe, and a failure on this member's side before the
// dial (memberRouteLocalError), whatever error it wraps.
func reachFailureOf(err error) reachFailure {
	var local memberRouteLocalError
	switch {
	case err == nil:
		return reachNotFailed
	case errors.As(err, &local):
		return reachOtherFailure
	case errors.Is(err, syscall.ECONNREFUSED),
		errors.Is(err, syscall.ECONNRESET),
		errors.Is(err, syscall.ECONNABORTED),
		errors.Is(err, syscall.EPIPE),
		errors.Is(err, io.EOF),
		errors.Is(err, io.ErrUnexpectedEOF):
		return reachRefused
	default:
		return reachOtherFailure
	}
}

// memberRouteLocalError is a dial on the member route that failed on this
// member's side before reaching the network: the admission's configuration
// (its grant may wait on the database). Its cause is kept for the log; the
// probe counts it as another failure.
type memberRouteLocalError struct{ err error }

func (e memberRouteLocalError) Error() string {
	return "member route dial not started: " + e.err.Error()
}
func (e memberRouteLocalError) Unwrap() error { return e.err }
