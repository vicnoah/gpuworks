package api

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/distribution"
)

// noChannelServer is a server whose console could switch the channel and
// upgrade itself, so what is refused below is refused for the channel alone.
type noChannelServer struct{ switchableServer }

func (s *noChannelServer) SelfUpgradeBlocker() string { return "" }

// noChannelRun is a server of an edition (acme) that publishes no online
// channel (distribution.Profile with no Sources). Every request the channel
// client would make is recorded and fails, so a test sees anything that tries
// to reach a source, the built-in community ones included.
func noChannelRun(t *testing.T) (*imageManifestRun, func() []string, *fakeNotices) {
	t.Helper()
	run := newImageManifestRun(t)
	var mu sync.Mutex
	var asked []string
	recording := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		asked = append(asked, req.URL.String())
		mu.Unlock()
		return nil, errors.New("no request may leave this test")
	})}
	run.deps.Outside = OutsideSources{Channel: distribution.Profile{Edition: "acme"}.Client(recording)}
	notices := &fakeNotices{}
	run.deps.Notices = notices
	run.deps.Server = &noChannelServer{switchableServer{channel: "release"}}
	run.router = Router(run.deps)
	return run, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), asked...)
	}, notices
}

// GWKS-612: a server of an edition with no online channel of its own used
// to read the community sources, send them its fleet report, and show
// "cannot check for updates, check the proxy". It now answers at once that there is
// no channel, offers no channel to pick, and asks nobody.
func TestUpdatesOfAnEditionWithoutAChannel(t *testing.T) {
	run, asked, notices := noChannelRun(t)
	const head = `{"channel":"release","channel_editable":false,"has_channel":false,"auto_check":true,` +
		`"checked_at":"0001-01-01T00:00:00Z","available":false,"unavailable_reason":"no_channel","sources":[],"server":{`
	for _, path := range []string{"/api/v1/updates", "/api/v1/updates?refresh=true"} {
		rec := run.do(http.MethodGet, path, "", "")
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), head) {
			t.Fatalf("GET %s = %d\n%s\nwant a body starting\n%s", path, rec.Code, rec.Body.String(), head)
		}
		if strings.Contains(rec.Body.String(), `"source":`) {
			t.Fatalf("GET %s names a source: %s", path, rec.Body.String())
		}
	}
	rec := run.do(http.MethodPost, "/api/v1/updates/prefetch", "", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("prefetch = %d", rec.Code)
	}
	if got := asked(); len(got) != 0 {
		t.Fatalf("a server without a channel asked %q", got)
	}
	if notices.refreshes != 0 {
		t.Fatalf("notices were refreshed %d times for a server without a channel", notices.refreshes)
	}
}

// What needs the channel says there is none, as a product error the console
// translates, instead of a 502 that blames the sources.
func TestChannelActionsOfAnEditionWithoutAChannel(t *testing.T) {
	run, asked, _ := noChannelRun(t)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/updates/server/versions?channel=release", ""},
		{http.MethodPost, "/api/v1/updates/server", ""},
		{http.MethodPost, "/api/v1/images/sync", ""},
		{http.MethodPost, "/api/v1/inference-templates/sync", ""},
		{http.MethodPut, "/api/v1/updates/channel", `{"channel":"nightly"}`},
	} {
		rec := run.do(tc.method, tc.path, "application/json", tc.body)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"UPDATE_NO_CHANNEL"`) {
			t.Fatalf("%s %s = %d %s, want 409 UPDATE_NO_CHANNEL", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
	if got := asked(); len(got) != 0 {
		t.Fatalf("a server without a channel asked %q", got)
	}
	if server := run.deps.Server.(*noChannelServer); len(server.saves) != 0 {
		t.Fatalf("the channel was saved as %q", server.saves)
	}
	// Uploading stays the way to update: it never needed the channel.
	rec := run.do(http.MethodPost, "/api/v1/images/import", "application/json", upstreamManifest)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload the image catalog = %d %s", rec.Code, rec.Body.String())
	}
}
