package download

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"syscall"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/pkg/modelrepo"
)

type timeoutError struct{}

func (timeoutError) Error() string   { return "fixture timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestTransportFailuresAreRetryable(t *testing.T) {
	timeout := &net.OpError{Op: "read", Net: "tcp", Err: timeoutError{}}
	reset := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	for _, err := range []error{
		io.EOF,
		fmt.Errorf("read response: %w", io.ErrUnexpectedEOF),
		context.DeadlineExceeded,
		fmt.Errorf("read: %w", context.DeadlineExceeded),
		timeout,
		reset,
		errors.New("net/http: TLS handshake timeout"),
	} {
		if _, ok := Retryable(err); !ok {
			t.Errorf("transient error was rejected: %T %v", err, err)
		}
	}
	for _, err := range []error{
		nil,
		context.Canceled,
		errors.New("download: unexpected probe status 401"),
		errors.New("checksum mismatch"),
		os.ErrPermission,
	} {
		if _, ok := Retryable(err); ok {
			t.Errorf("permanent/caller error was classified retryable: %T %v", err, err)
		}
	}
}

func TestTransientStatuses(t *testing.T) {
	for code, want := range map[int]bool{408: true, 429: true, 500: true, 502: true, 503: true, 504: true,
		200: false, 206: false, 400: false, 401: false, 403: false, 404: false, 416: false, 501: false, 505: false, 507: false} {
		if (Answer{Code: code}).Transient() != want {
			t.Errorf("%d: transient = %v, want %v", code, !want, want)
		}
	}
	// A server asking for time is asking to be asked again.
	for code := 100; code < 600; code++ {
		if (Answer{Code: code}).Throttled() && !(Answer{Code: code}).Transient() {
			t.Errorf("%d throttles but is not transient", code)
		}
	}
}

// A status means the same on a file transfer as on a listing: both error
// types the agent sees one in are classified by one rule (GWKS-762, where a
// transfer's 502 ended the download that a listing's 502 would have
// retried), wrapped or not.
func TestATransferStatusIsClassifiedLikeAListingStatus(t *testing.T) {
	for code := 100; code < 600; code++ {
		transfer := fmt.Errorf("download config.json: %w", &StatusError{Code: code, Detail: fmt.Sprintf("download: chunk 0 expected 206, got %d", code), RetryAfter: 7 * time.Second})
		listing := &modelrepo.StatusError{URL: "u", Code: code, Detail: "d", RetryAfter: 7 * time.Second}
		want := (Answer{Code: code}).Transient()
		transferWait, transferRetry := Retryable(transfer)
		listingWait, listingRetry := Retryable(listing)
		if transferRetry != want || listingRetry != want || transferWait != listingWait {
			t.Errorf("%d: transfer %v after %s, listing %v after %s; want %v", code, transferRetry, transferWait, listingRetry, listingWait, want)
		}
		if wantWait := time.Duration(0); modelrepo.Throttles(code) && transferWait != 7*time.Second || !modelrepo.Throttles(code) && transferWait != wantWait {
			t.Errorf("%d: wait %s; only a throttled answer carries the wait it named", code, transferWait)
		}
	}
}

// A member that forwards a request it cannot pass to the member able to
// serve it refuses with 503, the refusal header and Retry-After (the
// business refusal every member gives, internal/proto RefusalHeader). A
// fetch through it waits what the answer named and asks again.
func TestARefusedForwardIsRetriedAfterItsNamedWait(t *testing.T) {
	refusal := &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{
		"X-Gpuworks-Refusal": {"no_business_generation"}, "Retry-After": {"2"}}}
	err := fmt.Errorf("download model.safetensors: %w", statusError(refusal, "download: chunk 1 expected 206, got 503"))
	wait, ok := Retryable(err)
	if !ok || wait != 2*time.Second {
		t.Fatalf("Retryable = %s, %v; want a retry after 2s", wait, ok)
	}
}

// OwnAnswerOf reads only the answer an error is, not one it wraps, so a
// caller reducing several sources' failures to one cause keeps a group of
// different answers a group; AnswerOf finds the first wrapped answer.
func TestOwnAnswerOfDoesNotLookInsideWrappedErrors(t *testing.T) {
	notFound := &modelrepo.StatusError{Code: 404}
	busy := &StatusError{Code: 502}
	if a, ok := OwnAnswerOf(notFound); !ok || a.Code != 404 {
		t.Fatalf("OwnAnswerOf(404) = %+v, %v", a, ok)
	}
	if a, ok := OwnAnswerOf(busy); !ok || a.Code != 502 || !a.Transient() {
		t.Fatalf("OwnAnswerOf(502) = %+v, %v", a, ok)
	}
	for _, wrapped := range []error{
		fmt.Errorf("provider: %w", notFound),
		errors.Join(notFound, busy),
		fmt.Errorf("all sources: %w", errors.Join(notFound, context.DeadlineExceeded)),
	} {
		if a, ok := OwnAnswerOf(wrapped); ok {
			t.Errorf("OwnAnswerOf(%v) = %+v; a wrapped answer is not the error's own", wrapped, a)
		}
		if _, ok := AnswerOf(wrapped); !ok {
			t.Errorf("AnswerOf(%v) found no answer; it looks inside wrapped errors", wrapped)
		}
	}
	if _, ok := OwnAnswerOf(nil); ok {
		t.Fatal("nil is no answer")
	}
}
