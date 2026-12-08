package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/modelfetch"
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/modelmeta"
	"gpuworks.ai/gpuworks/pkg/modelrepo"
)

// startTLSHub runs serve over https, private, with LFS files on a second
// listener and a certificate the cert command issues for localhost and
// 127.0.0.1, and returns the hub's port, the LFS base, the access log's path,
// the served repository, and a client that trusts only the CA the command
// wrote: what a host gets by adding ca.pem to its trust store.
func startTLSHub(t *testing.T) (port, lfsBase, accessLogPath string, repo *repository, client *http.Client) {
	t.Helper()
	root, certs := t.TempDir(), t.TempDir()
	if _, err := seed(root); err != nil {
		t.Fatal(err)
	}
	repos, err := loadRepositories(root)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"cert", "--dir", certs, "--hosts", "localhost,127.0.0.1"}, &out); err != nil {
		t.Fatal(err)
	}
	accessLogPath = filepath.Join(t.TempDir(), "access.jsonl")
	ctx, cancel := context.WithCancel(context.Background())
	stdout := &lockedBuffer{}
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, []string{"--root", root, "--listen", "127.0.0.1:0", "--lfs-listen", "127.0.0.1:0",
			"--tls-cert", filepath.Join(certs, certFile), "--tls-key", filepath.Join(certs, keyFile),
			"--tokens", "hf_valid", "--private", "--access-log", accessLogPath}, stdout)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	var hubURL string
	for deadline := time.Now().Add(30 * time.Second); hubURL == "" && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		stdout.mu.Lock()
		printed := stdout.buf.String()
		stdout.mu.Unlock()
		for _, line := range strings.Split(printed, "\n") {
			if rest, ok := strings.CutPrefix(line, "lfs files at "); ok {
				lfsBase = rest
			}
			if rest, ok := strings.CutPrefix(line, "serving "); ok {
				hubURL = rest
			}
		}
	}
	if !strings.HasPrefix(hubURL, "https://127.0.0.1:") || !strings.HasPrefix(lfsBase, "https://127.0.0.1:") {
		t.Fatalf("serve printed hub %q and LFS %q, want both on https://127.0.0.1", hubURL, lfsBase)
	}
	caPEM, err := os.ReadFile(filepath.Join(certs, caCertFile))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatal("ca.pem holds no certificate")
	}
	client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	t.Cleanup(client.CloseIdleConnections)
	return strings.TrimPrefix(hubURL, "https://127.0.0.1:"), lfsBase, accessLogPath, repos[DefaultRepo], client
}

// lfsReads are the LFS object reads in the access log: whether each carried
// a login, and its answer.
func lfsReads(t *testing.T, path string) (withLogin, withoutLogin, refused int) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var entry struct {
			Path   string
			Login  bool
			Status int
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		switch {
		case !strings.HasPrefix(entry.Path, "/lfs-files/"):
		case entry.Status == http.StatusBadRequest:
			refused++
		case entry.Login:
			withLogin++
		default:
			withoutLogin++
		}
	}
	return withLogin, withoutLogin, refused
}

// The platform sends a stored Hugging Face token only over https, to the
// login's own host. Over the hub's TLS the token check, registration and
// download all carry it, and a private repository answers only with it; the
// same calls without the login are refused as the Hub refuses them.
func TestTokenPathOverTLS(t *testing.T) {
	port, lfsBase, accessLog, repo, client := startTLSHub(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	shard := repo.byPath["model-00001-of-00002.safetensors"]

	// The hub reached at the LFS listener's hostname (127.0.0.1), and at
	// another one (localhost): the client carries the login across the
	// redirect in the first case and drops it in the second, and the
	// download works either way, as from the Hub to its CDN.
	for _, name := range []string{"127.0.0.1", "localhost"} {
		t.Run(name, func(t *testing.T) {
			hubURL := "https://" + name + ":" + port
			host := name + ":" + port
			logins := []modelrepo.Login{{Host: host, Secret: "hf_valid"}}

			// The credential test of /api/v1/pull/credentials/{id}/test.
			if err := modelmeta.CheckHubToken(ctx, client, host, "hf_valid"); err != nil {
				t.Fatalf("a valid token: %v", err)
			}
			if err := modelmeta.CheckHubToken(ctx, client, host, "hf_wrong"); !errors.Is(err, modelmeta.ErrTokenRejected) {
				t.Fatalf("a wrong token = %v, want ErrTokenRejected", err)
			}

			// Registration: anonymous is denied, with the login it resolves.
			meta, err := modelmeta.FetchFrom(ctx, modelrepo.SourceHF, DefaultRepo, "", "", []string{hubURL}, client, nil)
			if err != nil {
				t.Fatal(err)
			}
			if meta.Answer.Outcome != modelmeta.OutcomeDenied || meta.Answer.Status != http.StatusUnauthorized {
				t.Fatalf("anonymous registration of a private repository = %+v, want denied 401", meta.Answer)
			}
			meta, err = modelmeta.FetchFrom(ctx, modelrepo.SourceHF, DefaultRepo, "", "", []string{hubURL}, client, logins)
			if err != nil {
				t.Fatal(err)
			}
			if meta.Arch != "Qwen3ForCausalLM" || meta.ResolvedRevision != repo.Commit {
				t.Fatalf("registration with the login = arch %q revision %q (answer %+v), want Qwen3ForCausalLM %s", meta.Arch, meta.ResolvedRevision, meta.Answer, repo.Commit)
			}

			// Download: the agent's fetch is refused the listing without the
			// login, and with it fetches a weight through the redirect.
			fetch := func(logins []modelrepo.Login) *modelfetch.Fetcher {
				fetcher, err := modelfetch.New(modelfetch.Config{
					Source: modelrepo.SourceHF, Repo: DefaultRepo,
					Candidates: []proto.ModelFetchCandidate{{Base: hubURL}},
					Client:     func(string) (*http.Client, error) { return client, nil },
					Retry:      modelfetch.RetryPolicy{MaxAttempts: 1, LastAttempts: 1, InitialBackoff: time.Millisecond, MaxBackoff: time.Millisecond},
					Logins:     logins,
				})
				if err != nil {
					t.Fatal(err)
				}
				return fetcher
			}
			if _, err := fetch(nil).List(ctx, repo.Commit); err == nil || !strings.Contains(err.Error(), "401") {
				t.Fatalf("an anonymous listing of a private repository = %v, want the Hub's 401", err)
			}
			fetcher := fetch(logins)
			if _, err := fetcher.List(ctx, repo.Commit); err != nil {
				t.Fatalf("listing with the login: %v", err)
			}
			before, _, _ := lfsReads(t, accessLog)
			dest := filepath.Join(t.TempDir(), "shard.safetensors")
			if err := fetcher.Fetch(ctx, modelfetch.File{Path: shard.Path, Revision: repo.Commit, Dest: dest, Concurrency: 2}, nil); err != nil {
				t.Fatalf("fetch with the login: %v", err)
			}
			if got := sha256File(t, dest); got != shard.SHA256 {
				t.Fatalf("downloaded sha256 %s, want %s", got, shard.SHA256)
			}
			after, _, refused := lfsReads(t, accessLog)
			// The LFS listener is at 127.0.0.1.
			if carried := after > before; carried != (name == "127.0.0.1") || refused != 0 {
				t.Fatalf("hub at %s: LFS reads with a login %d -> %d, refused %d; want the login carried only to the same hostname, nothing refused", name, before, after, refused)
			}
		})
	}

	// A probe of the LFS listener under a name of its own (lfs.test, which
	// no resolve was reached at) does not make that name the hub's: a login
	// sent there directly is still refused.
	lfsName := map[string]string{"Host": "lfs.test"}
	resp, _ := get(t, client, http.MethodGet, lfsBase+"/", lfsName)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET / on the LFS listener = %d, want 404", resp.StatusCode)
	}
	resp, body := get(t, client, http.MethodGet, lfsBase+"/lfs-files/"+DefaultRepo+"/"+shard.SHA256,
		map[string]string{"Host": "lfs.test", "Authorization": "Bearer hf_valid"})
	if resp.StatusCode != http.StatusBadRequest || string(body) != `{"error":"Only one auth mechanism allowed"}` {
		t.Fatalf("a login sent straight to the LFS listener as lfs.test = %d %.80q, want 400", resp.StatusCode, body)
	}

	// A host that has not trusted the CA cannot reach the hub at all.
	untrusted := &http.Client{Transport: &http.Transport{}}
	defer untrusted.CloseIdleConnections()
	var verification *tls.CertificateVerificationError
	if _, err := untrusted.Get("https://127.0.0.1:" + port + "/api/models/" + DefaultRepo); !errors.As(err, &verification) {
		t.Fatalf("a client without ca.pem = %v, want a certificate verification error", err)
	}
}

// whoami-v2 in the Hub's shapes, and a private repository's anonymous answer
// is a missing repository's.
func TestWhoamiAndPrivateAnswers(t *testing.T) {
	port, _, _, _, client := startTLSHub(t)
	hubURL := "https://127.0.0.1:" + port
	for _, tc := range []struct {
		path, auth string
		status     int
		body       string
	}{
		{"/api/whoami-v2", "", 401, `{"error":"Invalid username or password."}`},
		{"/api/whoami-v2", "Bearer hf_wrong", 401, `{"error":"Invalid credentials in Authorization header"}`},
		{"/api/whoami-v2", "Basic aGY6aGY=", 401, `{"error":"Invalid credentials in Authorization header"}`},
		{"/api/models/" + DefaultRepo, "", 401, `{"error":"Invalid username or password."}`},
		{"/" + DefaultRepo + "/resolve/main/config.json", "", 401, `{"error":"Invalid username or password."}`},
	} {
		header := map[string]string{}
		if tc.auth != "" {
			header["Authorization"] = tc.auth
		}
		resp, body := get(t, client, http.MethodGet, hubURL+tc.path, header)
		if resp.StatusCode != tc.status || string(body) != tc.body {
			t.Fatalf("%s (%q) = %d %s, want %d %s", tc.path, tc.auth, resp.StatusCode, body, tc.status, tc.body)
		}
	}
	resp, body := get(t, client, http.MethodGet, hubURL+"/api/whoami-v2", map[string]string{"Authorization": "Bearer hf_valid"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"type":"user"`) || !strings.Contains(string(body), `"name":"fake-user"`) {
		t.Fatalf("whoami with a valid token = %d %s", resp.StatusCode, body)
	}
}

// The cert command keeps one CA across runs, so a host that trusts ca.pem
// once trusts a certificate issued later for another host; a directory with
// half a CA is refused rather than replaced.
func TestCertKeepsItsCA(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	if _, err := issueCert(dir, []string{"hub-a.test"}, now); err != nil {
		t.Fatal(err)
	}
	ca, _ := os.ReadFile(filepath.Join(dir, caCertFile))
	if _, err := issueCert(dir, []string{"hub-b.test", "192.0.2.10"}, now); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(filepath.Join(dir, caCertFile)); !bytes.Equal(ca, again) {
		t.Fatal("a second cert run replaced the CA")
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	leafPEM, _ := os.ReadFile(filepath.Join(dir, certFile))
	leaf, err := parsePEM(leafPEM, "CERTIFICATE", x509.ParseCertificate)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"hub-b.test", "192.0.2.10"} {
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: pool}); err != nil {
			t.Fatalf("certificate for %s: %v", name, err)
		}
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "hub-a.test", Roots: pool}); err == nil {
		t.Fatal("the new certificate also names hub-a.test")
	}
	// key.pem stays private even when it was loosened in between.
	if err := os.Chmod(filepath.Join(dir, keyFile), 0o644); err != nil {
		t.Fatal(err)
	}
	caCert, err := parsePEM(ca, "CERTIFICATE", x509.ParseCertificate)
	if err != nil {
		t.Fatal(err)
	}
	// Near the CA's end the certificate ends with it; past it, cert refuses.
	if _, err := issueCert(dir, []string{"hub-b.test"}, caCert.NotAfter.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	leafPEM, _ = os.ReadFile(filepath.Join(dir, certFile))
	if late, err := parsePEM(leafPEM, "CERTIFICATE", x509.ParseCertificate); err != nil || !late.NotAfter.Equal(caCert.NotAfter) {
		t.Fatalf("a certificate issued a day before the CA ends = %v %v, want it to end with the CA at %v", late, err, caCert.NotAfter)
	}
	if info, err := os.Stat(filepath.Join(dir, keyFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key.pem = %v %v, want mode 0600", info, err)
	}
	if _, err := issueCert(dir, []string{"hub-b.test"}, caCert.NotAfter.Add(time.Minute)); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("issuing from an expired CA = %v, want it refused", err)
	}
	for _, host := range []string{"hub.example:8890", "[::1]"} {
		if _, err := issueCert(dir, []string{host}, now); err == nil {
			t.Fatalf("a certificate for %q was issued, want the host refused", host)
		}
	}

	half := t.TempDir()
	if err := os.WriteFile(filepath.Join(half, caCertFile), ca, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := issueCert(half, []string{"hub.test"}, now); err == nil || !strings.Contains(err.Error(), "or neither") {
		t.Fatalf("a directory with ca.pem but no key = %v, want it refused", err)
	}

	var out bytes.Buffer
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"cert", "--dir", dir}, "--hosts are required"},
		{[]string{"serve", "--root", "x", "--tls-cert", "c.pem"}, "go together"},
		{[]string{"serve", "--root", "x", "--private"}, "needs --tokens"},
	} {
		if err := run(tc.args, &out); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("run %v = %v, want an error about %q", tc.args, err, tc.want)
		}
	}
}
