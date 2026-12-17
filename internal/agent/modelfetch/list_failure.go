package modelfetch

import (
	"context"
	"errors"
	"io"
	"net"
	"syscall"

	"gpuworks.ai/gpuworks/internal/agent/download"
	"gpuworks.ai/gpuworks/internal/proto"
)

// ListingErrorCode classifies the final listing failure, never an in-flight
// retry. Unknown or mixed source failures retain their complete detail without
// inventing one cause for the whole task. It does not inspect error text.
func ListingErrorCode(err error) string {
	if err == nil || errors.Is(err, context.Canceled) {
		return ""
	}
	if group, ok := err.(interface{ Unwrap() []error }); ok {
		code := ""
		for i, cause := range group.Unwrap() {
			next := ListingErrorCode(cause)
			if next == "" || (i > 0 && next != code) {
				return ""
			}
			code = next
		}
		return code
	}
	// Only the answer err itself is: a wrapped one is reached by the
	// unwrapping below, so a group of different causes stays without one.
	if answer, ok := download.OwnAnswerOf(err); ok {
		switch {
		case answer.Code == 404 || answer.Code == 410:
			return proto.ErrorModelDownloadSourceNotFound
		case answer.Code == 401 || answer.Code == 403:
			return proto.ErrorModelDownloadSourceAccessDenied
		case answer.Code == 429:
			return proto.ErrorModelDownloadSourceThrottled
		case answer.Transient():
			return proto.ErrorModelDownloadNetworkExhausted
		case answer.Code == 400 || answer.Code == 405 || answer.Code == 422 || answer.Code == 501 || answer.Code == 505:
			return proto.ErrorModelDownloadSourceRejected
		default:
			return ""
		}
	}
	if transport, ok := err.(net.Error); ok && (transport.Timeout() || transport.Temporary()) { //nolint:staticcheck // Legacy transports still report temporary DNS/connection failures this way.
		return proto.ErrorModelDownloadNetworkExhausted
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok && wrapped.Unwrap() != nil {
		return ListingErrorCode(wrapped.Unwrap())
	}
	for _, cause := range []error{context.DeadlineExceeded, io.EOF, io.ErrUnexpectedEOF, syscall.ECONNRESET, syscall.ECONNABORTED, syscall.ECONNREFUSED, syscall.EPIPE} {
		if errors.Is(err, cause) {
			return proto.ErrorModelDownloadNetworkExhausted
		}
	}
	return ""
}
