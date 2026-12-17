package modelfetch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/pkg/modelrepo"
)

func TestListingFinalFailureClassification(t *testing.T) {
	status := func(code int) error { return fmt.Errorf("provider: %w", &modelrepo.StatusError{Code: code}) }
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"not found", status(404), proto.ErrorModelDownloadSourceNotFound},
		{"gone", status(410), proto.ErrorModelDownloadSourceNotFound},
		{"unauthorized", status(401), proto.ErrorModelDownloadSourceAccessDenied},
		{"forbidden", status(403), proto.ErrorModelDownloadSourceAccessDenied},
		{"throttled", status(429), proto.ErrorModelDownloadSourceThrottled},
		{"unavailable", status(503), proto.ErrorModelDownloadNetworkExhausted},
		{"bad request", status(400), proto.ErrorModelDownloadSourceRejected},
		{"deadline", fmt.Errorf("listing: %w", context.DeadlineExceeded), proto.ErrorModelDownloadNetworkExhausted},
		{"temporary DNS", &net.DNSError{Err: "try later", IsTemporary: true}, proto.ErrorModelDownloadNetworkExhausted},
		{"same causes", errors.Join(status(404), status(410)), proto.ErrorModelDownloadSourceNotFound},
		{"mixed wrapped causes", fmt.Errorf("all sources: %w", errors.Join(status(404), context.DeadlineExceeded)), ""},
		{"mixed authentication", errors.Join(status(403), status(500)), ""},
		{"cancel", context.Canceled, ""},
		{"mixed cancel", errors.Join(context.Canceled, context.DeadlineExceeded), ""},
		{"unknown status", status(418), ""},
		{"local failure", os.ErrPermission, ""},
		{"untyped message", errors.New("HTTP 404: context deadline exceeded"), ""},
		{"nil", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ListingErrorCode(tc.err); got != tc.want {
				t.Fatalf("code=%q want=%q error=%v", got, tc.want, tc.err)
			}
		})
	}
}

func TestListingMixedSourcesDoNotInventOneTaskCause(t *testing.T) {
	missing, busy := newHub(t, modelFiles()), newHub(t, modelFiles())
	missing.listStatus, busy.listStatus = 404, 502
	f := newFetcher(t, nil, &run{}, missing.URL, busy.URL)
	_, err := f.List(context.Background(), commit)
	if err == nil || ListingErrorCode(err) != "" {
		t.Fatalf("mixed exhausted sources were misclassified: %v", err)
	}
}

// recoveringHub is a hub whose listing answers 502 for its first
// listingFailures requests, and whose weight transfers (every request for
// the weights but the size probe, ranged or not) answer 502 for its first
// transferFailures, the way a forwarding entry answers
// while the member holding the files is briefly unreachable; then it serves.
type recoveringHub struct {
	*hub
	mu                                sync.Mutex
	listingFailures, transferFailures int
	refused                           int
}

func newRecoveringHub(t *testing.T, files map[string][]byte, listingFailures, transferFailures int) *recoveringHub {
	t.Helper()
	h := &recoveringHub{hub: newHub(t, files), listingFailures: listingFailures, transferFailures: transferFailures}
	h.Config.Handler = http.HandlerFunc(h.serve)
	return h
}

func (h *recoveringHub) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	refuse := false
	switch {
	case strings.HasPrefix(r.URL.Path, "/api/models/") && h.listingFailures > 0:
		h.listingFailures--
		refuse = true
	case strings.HasPrefix(r.URL.Path, "/cdn/") && r.Header.Get("Range") != "bytes=0-0" && h.transferFailures > 0:
		h.transferFailures--
		refuse = true
	}
	if refuse {
		h.refused++
	}
	h.mu.Unlock()
	if refuse {
		http.Error(w, "the member holding the package did not answer", http.StatusBadGateway)
		return
	}
	h.hub.serve(w, r)
}

// One source does not have the model (404) and the other answers 502 for a
// while and then recovers: the fetch moves past the first, waits out the
// second at its address and downloads everything from it. A 502 that
// recovers within the attempts is not a failure, so nothing has to be
// classified.
func TestAMissingSourceAndARecoveringOneDownload(t *testing.T) {
	sleeps(t)
	files := modelFiles()
	missing := newHub(t, files)
	missing.listStatus = http.StatusNotFound
	busy := newRecoveringHub(t, files, 2, 1)
	r, dir := &run{}, t.TempDir()
	if err := fetchAll(t, newFetcher(t, &cooler{}, r, missing.URL, busy.URL), commit, dir); err != nil {
		t.Fatalf("a 404 source and a recovering 502 source ended the download: %v (code %q)", err, ListingErrorCode(err))
	}
	assertFiles(t, dir, files)
	busy.mu.Lock()
	refused := busy.refused
	busy.mu.Unlock()
	if refused != 3 {
		t.Fatalf("the recovering source refused %d requests, want its 2 listings and 1 weight transfer", refused)
	}
	if len(r.switches) != 1 || r.switches[0].From != missing.host() {
		t.Fatalf("switches = %+v, want one away from the missing source", r.switches)
	}
}
