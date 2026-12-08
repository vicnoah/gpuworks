package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"log/slog"
)

// A management write is logged with the client that sent it and the
// credential it used, so it can be traced to its sign-in: the address is
// resolved as the login throttle does (X-Forwarded-For only through a listed
// proxy, walked from the nearest hop), the socket peer is added when it
// differs, and the credential is a short reference, never the secret or its
// hash. A sign-in logs the reference of the session it opened, so a later
// write with that session carries the same one. Reads and inference
// requests are left as they were.
func TestAccessLogNamesTheClientAndCredentialOfAManagementWrite(t *testing.T) {
	var logs strings.Builder
	log := slog.New(slog.NewTextHandler(&logs, nil))
	dir := t.TempDir()
	application, err := New(Config{Addr: "127.0.0.1:0", DataDir: dir, DBPath: dir + "/gpuworks.db", AdminUser: "admin",
		AdminPassword: "gpuworks-test-password-2026", TrustedProxies: "192.0.2.10"}, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { application.proxy.Close() })
	t.Cleanup(func() {
		if err := application.Close(); err != nil {
			t.Errorf("app.Close: %v", err)
		}
	})
	send := func(method, path, body, peer, xff, cookie, bearer string) (*httptest.ResponseRecorder, string) {
		t.Helper()
		logs.Reset()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = peer
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: "gpuworks_session", Value: cookie})
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		application.http.Handler.ServeHTTP(rec, req)
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, `msg="http request"`) {
				return rec, line
			}
		}
		t.Fatalf("%s %s logged no request line:\n%s", method, path, logs.String())
		return nil, ""
	}
	credential := regexp.MustCompile(` credential=(\S+)`)

	// Signing in through the listed proxy: the forwarded client is the
	// address, the proxy is the peer, and the new session is named.
	rec, line := send(http.MethodPost, "/api/v1/auth/login", `{"username":"admin","password":"gpuworks-test-password-2026"}`,
		"192.0.2.10:41000", "198.51.100.9", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %s", rec.Code, rec.Body)
	}
	var session string
	for _, c := range rec.Result().Cookies() {
		if c.Name == "gpuworks_session" {
			session = c.Value
		}
	}
	signedIn := credential.FindStringSubmatch(line)
	if session == "" || signedIn == nil || !strings.Contains(line, "client_addr=198.51.100.9") || !strings.Contains(line, "peer_addr=192.0.2.10") {
		t.Fatalf("login line lacks the client, the peer or the session:\n%s", line)
	}
	if !strings.HasPrefix(signedIn[1], "s:") || strings.Contains(line, session) {
		t.Fatalf("login line names the session %q, want an s: reference and never the secret:\n%s", signedIn[1], line)
	}

	// A write with that session, from an unlisted proxy: its forwarded
	// header is not believed, the socket peer is the client, and the
	// credential is the sign-in's.
	rec, line = send(http.MethodPost, "/api/v1/platform-tokens", `{"name":"ci","scope":"write"}`,
		"192.0.2.20:41001", "198.51.100.66", session, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create token = %d %s", rec.Code, rec.Body)
	}
	if got := credential.FindStringSubmatch(line); got == nil || got[1] != signedIn[1] {
		t.Fatalf("write line credential = %v, want the sign-in's %s:\n%s", got, signedIn[1], line)
	}
	if !strings.Contains(line, "client_addr=192.0.2.20") || strings.Contains(line, "peer_addr=") || strings.Contains(line, "198.51.100.66") {
		t.Fatalf("an unlisted proxy's forwarded address was believed:\n%s", line)
	}
	var created struct {
		Token string `json:"token"`
		Item  struct {
			Prefix string `json:"prefix"`
		} `json:"item"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.Item.Prefix == "" {
		t.Fatalf("token body = %s (%v)", rec.Body, err)
	}

	// A direct client cannot forge its address, and a platform token is
	// named by the prefix the console lists it under.
	rec, line = send(http.MethodPost, "/api/v1/auth/activity", "", "203.0.113.5:41002", "198.51.100.77", "", created.Token)
	if !strings.Contains(line, "client_addr=203.0.113.5") || strings.Contains(line, "198.51.100.77") ||
		!strings.Contains(line, "credential="+created.Item.Prefix) || strings.Contains(line, created.Token) {
		t.Fatalf("platform-token write line (%d):\n%s", rec.Code, line)
	}

	// Reads stay as they were.
	_, line = send(http.MethodGet, "/api/v1/nodes", "", "203.0.113.5:41003", "", session, "")
	if strings.Contains(line, "client_addr=") || strings.Contains(line, "credential=") {
		t.Fatalf("a read carries the write fields:\n%s", line)
	}
}
