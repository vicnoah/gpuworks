package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/modelfetch"
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/modelmeta"
	"gpuworks.ai/gpuworks/pkg/bench/tokenizer"
	"gpuworks.ai/gpuworks/pkg/modelrepo"
	"gpuworks.ai/gpuworks/pkg/safetensors"
)

// lockedBuffer collects the access log across handler goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

type logLine struct {
	Method, Path, Query, Range string
	Status                     int
	Bytes                      int64
}

func (b *lockedBuffer) lines(t *testing.T) []logLine {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []logLine
	for _, raw := range strings.Split(strings.TrimSpace(b.buf.String()), "\n") {
		if raw == "" {
			continue
		}
		var line logLine
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("access log line %q: %v", raw, err)
		}
		out = append(out, line)
	}
	return out
}

// startHub seeds a root, loads it and serves it the way serve does; with
// lfsHost, LFS files are redirected to a second listener as with
// --lfs-listen.
func startHub(t *testing.T, lfsHost bool) (*httptest.Server, *hub, *lockedBuffer) {
	t.Helper()
	root := t.TempDir()
	if _, err := seed(root); err != nil {
		t.Fatal(err)
	}
	repos, err := loadRepositories(root)
	if err != nil {
		t.Fatal(err)
	}
	log := &lockedBuffer{}
	h := &hub{repos: repos, log: &accessLog{out: log}, tokens: map[string]bool{"hf_valid": true}}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	if lfsHost {
		lfs := httptest.NewServer(h)
		t.Cleanup(lfs.Close)
		h.lfsBase = lfs.URL
	}
	return srv, h, log
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// The server's registration reads the record, pins the default branch to the
// commit and sizes the weights from the index; the agent's fetch lists the
// pinned commit and downloads every file in ranges, following the LFS
// redirect to the other host. Both are the platform's own code.
func TestPlatformRegistersAndDownloadsFromEitherSite(t *testing.T) {
	srv, h, log := startHub(t, true)
	repo := h.repos[DefaultRepo]
	var indexTotal int64
	{
		raw, err := os.ReadFile(repo.byPath["model.safetensors.index.json"].Disk)
		if err != nil {
			t.Fatal(err)
		}
		info, err := safetensors.ParseIndexJSON(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		indexTotal = info.TotalBytes
	}
	for _, source := range []string{modelrepo.SourceHF, modelrepo.SourceMS} {
		t.Run(source, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			meta, err := modelmeta.FetchFrom(ctx, source, DefaultRepo, "", "", []string{srv.URL}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if meta.Arch != "Qwen3ForCausalLM" || meta.ResolvedRevision != repo.Commit || meta.WeightBytes != indexTotal || meta.Endpoint != srv.URL {
				t.Fatalf("metadata = arch %q revision %q weights %d endpoint %q, want Qwen3ForCausalLM %s %d %s",
					meta.Arch, meta.ResolvedRevision, meta.WeightBytes, meta.Endpoint, repo.Commit, indexTotal, srv.URL)
			}
			if created := meta.OriginCreatedAt; created == nil || !created.Equal(repo.Created.Truncate(time.Millisecond)) && !created.Equal(repo.Created.Truncate(time.Second)) || meta.LogoURL != "" {
				t.Fatalf("created = %v logo %q, want the repository's %v and no logo", created, meta.LogoURL, repo.Created)
			}

			fetcher, err := modelfetch.New(modelfetch.Config{
				Source: source, Repo: DefaultRepo,
				Candidates: []proto.ModelFetchCandidate{{Base: srv.URL}},
				Client:     func(string) (*http.Client, error) { return srv.Client(), nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			files, err := fetcher.List(ctx, meta.ResolvedRevision)
			if err != nil {
				t.Fatal(err)
			}
			var listed []string
			for _, f := range files {
				listed = append(listed, f.Path)
				if want := repo.byPath[f.Path]; want == nil || want.Size != f.Size {
					t.Fatalf("listed %s size %d, want a repository file of that size", f.Path, f.Size)
				}
				if source == modelrepo.SourceMS && f.Revision != repo.Commit {
					t.Fatalf("ModelScope listed %s at %q, want the commit %s", f.Path, f.Revision, repo.Commit)
				}
			}
			sort.Strings(listed)
			if len(listed) != len(repo.Files) {
				t.Fatalf("listed %v, want all %d files", listed, len(repo.Files))
			}
			dest := t.TempDir()
			for _, f := range files {
				target := filepath.Join(dest, filepath.FromSlash(f.Path))
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := fetcher.Fetch(ctx, modelfetch.File{Path: f.Path, Revision: meta.ResolvedRevision, Dest: target, Concurrency: 4}, nil); err != nil {
					t.Fatalf("fetch %s: %v", f.Path, err)
				}
				if got, want := sha256File(t, target), repo.byPath[f.Path].SHA256; got != want {
					t.Fatalf("%s sha256 = %s, want %s", f.Path, got, want)
				}
			}
		})
	}
	// The weights were fetched in ranges: on the Hub through the redirect to
	// the LFS object, on ModelScope directly.
	var redirected, lfsRanges, msRanges int
	for _, line := range log.lines(t) {
		switch {
		case line.Status == http.StatusFound && strings.HasSuffix(line.Path, ".safetensors"):
			redirected++
		case strings.HasPrefix(line.Path, "/lfs-files/") && line.Status == http.StatusPartialContent && line.Range != "":
			lfsRanges++
		case strings.HasPrefix(line.Path, "/models/") && strings.HasSuffix(line.Path, ".safetensors") && line.Status == http.StatusPartialContent:
			msRanges++
		}
	}
	if redirected == 0 || lfsRanges == 0 || msRanges == 0 {
		t.Fatalf("redirects %d, ranged LFS reads %d, ranged ModelScope reads %d; want each", redirected, lfsRanges, msRanges)
	}
}

// What registration concludes from the error answers: the outcomes the
// platform derives from the real sites' answers.
func TestErrorAnswersReadAsTheSitesDo(t *testing.T) {
	srv, _, _ := startHub(t, false)
	for name, tc := range map[string]struct {
		source, repo, revision string
		want                   modelmeta.Outcome
		status                 int
	}{
		"hub, anonymous, no such repository": {modelrepo.SourceHF, "nobody/missing", "main", modelmeta.OutcomeDenied, 401},
		"hub, no such revision":              {modelrepo.SourceHF, DefaultRepo, "deadbeef", modelmeta.OutcomeRevisionNotFound, 404},
		"modelscope, no such repository":     {modelrepo.SourceMS, "nobody/missing", "master", modelmeta.OutcomeRepoNotFound, 404},
		"modelscope, no such revision":       {modelrepo.SourceMS, DefaultRepo, "deadbeef", modelmeta.OutcomeRevisionNotFound, 404},
	} {
		meta, err := modelmeta.FetchFrom(context.Background(), tc.source, tc.repo, tc.revision, "", []string{srv.URL}, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if meta.Answer.Outcome != tc.want || meta.Answer.Status != tc.status {
			t.Fatalf("%s: answer = %+v, want %s %d", name, meta.Answer, tc.want, tc.status)
		}
	}
}

func get(t *testing.T, client *http.Client, method, url string, header map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, body
}

// The wire details a client other than gpuworks's may lean on: headers,
// ranges, HEAD and the error headers.
func TestWireAnswers(t *testing.T) {
	srv, h, _ := startHub(t, false)
	repo := h.repos[DefaultRepo]
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	shard := repo.byPath["model-00002-of-00002.safetensors"]
	content, err := os.ReadFile(shard.Disk)
	if err != nil {
		t.Fatal(err)
	}

	resp, _ := get(t, noRedirect, http.MethodGet, srv.URL+"/"+DefaultRepo+"/resolve/main/"+shard.Path, nil)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("X-Repo-Commit") != repo.Commit ||
		resp.Header.Get("X-Linked-Etag") != `"`+shard.SHA256+`"` || resp.Header.Get("X-Linked-Size") != itoa(shard.Size) {
		t.Fatalf("LFS resolve = %d %v, want a 302 naming the commit, digest and size", resp.StatusCode, resp.Header)
	}
	resp, body := get(t, srv.Client(), http.MethodGet, srv.URL+"/"+DefaultRepo+"/resolve/"+repo.Commit+"/"+shard.Path, map[string]string{"Range": "bytes=-16"})
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, content[len(content)-16:]) ||
		resp.Header.Get("Content-Range") != "bytes "+itoa(shard.Size-16)+"-"+itoa(shard.Size-1)+"/"+itoa(shard.Size) {
		t.Fatalf("suffix range through the redirect = %d %q %v", resp.StatusCode, resp.Header.Get("Content-Range"), len(body))
	}
	resp, _ = get(t, srv.Client(), http.MethodGet, srv.URL+"/"+DefaultRepo+"/resolve/main/"+shard.Path, map[string]string{"Range": "bytes=" + itoa(shard.Size) + "-"})
	if resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("range past the end = %d, want 416", resp.StatusCode)
	}
	resp, body = get(t, srv.Client(), http.MethodHead, srv.URL+"/"+DefaultRepo+"/resolve/main/config.json", nil)
	config := repo.byPath["config.json"]
	if resp.StatusCode != http.StatusOK || len(body) != 0 || resp.ContentLength != config.Size || resp.Header.Get("ETag") != `"`+config.BlobID+`"` {
		t.Fatalf("HEAD config.json = %d len %d etag %q", resp.StatusCode, resp.ContentLength, resp.Header.Get("ETag"))
	}

	for _, tc := range []struct {
		url, auth  string
		status     int
		code, body string
	}{
		{"/" + DefaultRepo + "/resolve/main/missing.json", "", 404, "EntryNotFound", `{"error":"Entry not found"}`},
		{"/nobody/missing/resolve/main/config.json", "", 401, "", `{"error":"Invalid username or password."}`},
		{"/api/models/nobody/missing", "Bearer hf_valid", 404, "RepoNotFound", `{"error":"Repository not found"}`},
		{"/api/models/" + DefaultRepo, "Bearer hf_wrong", 401, "", `{"error":"Invalid credentials in Authorization header"}`},
		// An LFS object on a hostname the hub was not reached at, the CDN's.
		{"/lfs-files/" + DefaultRepo + "/" + shard.SHA256, "Bearer hf_valid", 400, "", `{"error":"Only one auth mechanism allowed"}`},
		{"/api/models/" + DefaultRepo + "/revision/v9", "", 404, "RevisionNotFound", `{"error":"Invalid rev id: v9"}`},
	} {
		header := map[string]string{}
		if tc.auth != "" {
			header["Authorization"] = tc.auth
		}
		if strings.HasPrefix(tc.url, "/lfs-files/") {
			header["Host"] = "cdn.test"
		}
		resp, body := get(t, srv.Client(), http.MethodGet, srv.URL+tc.url, header)
		if resp.StatusCode != tc.status || resp.Header.Get("X-Error-Code") != tc.code || string(body) != tc.body {
			t.Fatalf("%s = %d %q %s, want %d %q %s", tc.url, resp.StatusCode, resp.Header.Get("X-Error-Code"), body, tc.status, tc.code, tc.body)
		}
	}
	resp, _ = get(t, srv.Client(), http.MethodPost, srv.URL+"/api/models/"+DefaultRepo, nil)
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d, want 405", resp.StatusCode)
	}

	// The tree lists the top level, or everything with recursive=true.
	_, body = get(t, srv.Client(), http.MethodGet, srv.URL+"/api/models/"+DefaultRepo+"/tree/main?recursive=true", nil)
	var tree []struct {
		Type, Path string
		Size       int64
		LFS        *struct{ Oid string } `json:"lfs"`
	}
	if err := json.Unmarshal(body, &tree); err != nil || len(tree) != len(repo.Files) {
		t.Fatalf("tree = %s (%v), want %d files", body, err, len(repo.Files))
	}
	for _, item := range tree {
		if want := repo.byPath[item.Path]; item.Type != "file" || item.Size != want.Size || (item.LFS != nil) != want.LFS || (want.LFS && item.LFS.Oid != want.SHA256) {
			t.Fatalf("tree item %+v does not describe %+v", item, want)
		}
	}
}

// The seeded weights are what the config says, in files a safetensors
// reader accepts, and the index totals them; the tokenizer loads.
func TestSeededModelIsConsistent(t *testing.T) {
	root := t.TempDir()
	dir, err := seed(root)
	if err != nil {
		t.Fatal(err)
	}
	var index struct {
		Metadata struct {
			TotalSize int64 `json:"total_size"`
		} `json:"metadata"`
		WeightMap map[string]string `json:"weight_map"`
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "model.safetensors.index.json"))
	if err := json.Unmarshal(raw, &index); err != nil {
		t.Fatal(err)
	}
	var total int64
	seen := 0
	for _, tensors := range tinyTensors() {
		for _, want := range tensors {
			shard := index.WeightMap[want.Name]
			f, err := os.Open(filepath.Join(dir, shard))
			if err != nil {
				t.Fatalf("%s in %q: %v", want.Name, shard, err)
			}
			header, err := safetensors.ParseHeader(f)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			got := header[want.Name]
			n := int64(2)
			for i, d := range want.Shape {
				n *= int64(d)
				if got.Shape[i] != int64(d) {
					t.Fatalf("%s shape %v, want %v", want.Name, got.Shape, want.Shape)
				}
			}
			if got.Dtype != "BF16" || got.Offsets[1]-got.Offsets[0] != n {
				t.Fatalf("%s = %+v, want BF16 of %d bytes", want.Name, got, n)
			}
			total += n
			seen++
		}
	}
	if seen != len(index.WeightMap) || total != index.Metadata.TotalSize {
		t.Fatalf("index maps %d tensors totalling %d, want %d totalling %d", len(index.WeightMap), index.Metadata.TotalSize, seen, total)
	}
	tok, err := os.Open(filepath.Join(dir, "tokenizer.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer tok.Close()
	if _, err := tokenizer.Load(tok); err != nil {
		t.Fatalf("tokenizer.json: %v", err)
	}
	// Seeding again keeps the repository, and so its commit.
	before, _ := loadRepositories(root)
	if _, err := seed(root); err != nil {
		t.Fatal(err)
	}
	after, _ := loadRepositories(root)
	if before[DefaultRepo].Commit != after[DefaultRepo].Commit {
		t.Fatal("seeding an existing root changed the commit")
	}
}

func TestPacedResponsesTakeTheirTime(t *testing.T) {
	root := t.TempDir()
	if _, err := seed(root); err != nil {
		t.Fatal(err)
	}
	repos, err := loadRepositories(root)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&hub{repos: repos, rateLimit: 256 << 10})
	defer srv.Close()
	started := time.Now()
	resp, body := get(t, srv.Client(), http.MethodGet, srv.URL+"/"+DefaultRepo+"/resolve/main/model-00002-of-00002.safetensors", map[string]string{"Range": "bytes=0-131071"})
	if resp.StatusCode != http.StatusPartialContent || len(body) != 128<<10 {
		t.Fatalf("paced range = %d, %d bytes", resp.StatusCode, len(body))
	}
	if took := time.Since(started); took < 400*time.Millisecond {
		t.Fatalf("128 KiB at 256 KiB/s took %v, want about half a second", took)
	}
}

func TestCommandLine(t *testing.T) {
	var out bytes.Buffer
	for _, args := range [][]string{nil, {"serve"}, {"seed"}, {"mirror"}} {
		if err := run(args, &out); err == nil {
			t.Fatalf("run %v succeeded, want a usage error", args)
		}
	}
	if err := run([]string{"serve", "--root", t.TempDir()}, &out); err == nil || !strings.Contains(err.Error(), "no repository") {
		t.Fatalf("serve on an empty root = %v, want it refused", err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"serve", "--root", "x", "--rate-limit-kib", "-1"}, "must not be negative"},
		{[]string{"serve", "--root", "x", "--lfs-url", "http://cdn"}, "needs --lfs-listen"},
		{[]string{"serve", "--root", "x", "--lfs-listen", "0.0.0.0:0"}, "needs --lfs-url"},
		{[]string{"serve", "--root", "x", "--lfs-listen", ":0"}, "needs --lfs-url"},
	} {
		if err := run(tc.args, &out); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("run %v = %v, want a usage error about %q", tc.args, err, tc.want)
		}
	}
	root := t.TempDir()
	if err := run([]string{"seed", "--root", root}, &out); err != nil || !strings.Contains(out.String(), "seeded "+DefaultRepo) {
		t.Fatalf("seed = %v, %q", err, out.String())
	}
}

// A throttled listing and a download cut off mid-file, injected through the
// fake's faults: the agent's fetch waits out the 429 and resumes the file.
// The cut is queued twice: the downloader's one-byte range probe takes the
// first use without reaching the limit.
func TestFetchRidesOutInjectedFaults(t *testing.T) {
	srv, h, log := startHub(t, false)
	repo := h.repos[DefaultRepo]
	for _, f := range []string{
		`{"path":"/api/models/","status":429,"retry_after":"1","count":1}`,
		`{"path":"/lfs-files/","truncate_after":100000,"count":2}`,
	} {
		resp, err := http.Post(srv.URL+"/_fake/faults", "application/json", strings.NewReader(f))
		if err != nil || resp.StatusCode != http.StatusNoContent {
			t.Fatalf("queue %s = %v %v", f, resp, err)
		}
		resp.Body.Close()
	}
	if resp, _ := http.Post(srv.URL+"/_fake/faults", "application/json", strings.NewReader(`{"status":503,"truncate_after":5,"count":1}`)); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a fault both failing and cutting = %d, want 400", resp.StatusCode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var retries int
	fetcher, err := modelfetch.New(modelfetch.Config{
		Source: modelrepo.SourceHF, Repo: DefaultRepo,
		Candidates: []proto.ModelFetchCandidate{{Base: srv.URL}},
		Client:     func(string) (*http.Client, error) { return srv.Client(), nil },
		Retry:      modelfetch.RetryPolicy{MaxAttempts: 4, LastAttempts: 4, InitialBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond},
		OnRetry:    func(string, int, int, time.Duration, error) { retries++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fetcher.List(ctx, repo.Commit); err != nil {
		t.Fatal(err)
	}
	shard := repo.byPath["model-00001-of-00002.safetensors"]
	dest := filepath.Join(t.TempDir(), "shard.safetensors")
	if err := fetcher.Fetch(ctx, modelfetch.File{Path: shard.Path, Revision: repo.Commit, Dest: dest, Concurrency: 1}, nil); err != nil {
		t.Fatal(err)
	}
	if got := sha256File(t, dest); got != shard.SHA256 {
		t.Fatalf("resumed shard sha256 = %s, want %s", got, shard.SHA256)
	}
	var throttled, cut bool
	for _, line := range log.lines(t) {
		throttled = throttled || (line.Status == http.StatusTooManyRequests && strings.HasPrefix(line.Path, "/api/models/"))
		cut = cut || (strings.HasPrefix(line.Path, "/lfs-files/") && line.Bytes == 100000)
	}
	if !throttled || !cut || retries < 2 {
		t.Fatalf("throttled %v, cut %v, retries %d; want the 429 waited out and the cut file retried", throttled, cut, retries)
	}
}

// A hub client's cache snapshot, whose files are links into a blob store,
// serves as the repository the links point at.
func TestSnapshotOfLinksIsARepository(t *testing.T) {
	seeded := t.TempDir()
	dir, err := seed(seeded)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	snapshot := filepath.Join(root, "acme", "linked")
	if err := os.MkdirAll(snapshot, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if err := os.Symlink(filepath.Join(dir, entry.Name()), filepath.Join(snapshot, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
	repos, err := loadRepositories(root)
	if err != nil {
		t.Fatal(err)
	}
	original, _ := loadRepositories(seeded)
	if linked := repos["acme/linked"]; linked == nil || len(linked.Files) != len(original[DefaultRepo].Files) || linked.Commit != original[DefaultRepo].Commit {
		t.Fatalf("linked snapshot = %+v, want the seeded repository's files and commit", linked)
	}

	// A repository, or a whole organisation, that is itself a link.
	if err := os.Symlink(dir, filepath.Join(root, "acme", "repo-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "acme"), filepath.Join(root, "org-link")); err != nil {
		t.Fatal(err)
	}
	repos, err = loadRepositories(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"acme/repo-link", "org-link/linked", "org-link/repo-link"} {
		if repo := repos[id]; repo == nil || repo.Commit != original[DefaultRepo].Commit {
			t.Fatalf("%s = %+v, want the seeded repository", id, repo)
		}
	}

	// A linked subdirectory is part of the repository; a link back up does
	// not loop.
	nested := filepath.Join(t.TempDir(), "acme", "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "config.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, filepath.Join(nested, "weights")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(nested, filepath.Join(nested, "loop")); err != nil {
		t.Fatal(err)
	}
	repos, err = loadRepositories(filepath.Dir(filepath.Dir(nested)))
	if err != nil {
		t.Fatal(err)
	}
	got := repos["acme/nested"]
	if got == nil || got.byPath["config.json"] == nil || got.byPath["weights/model-00001-of-00002.safetensors"] == nil ||
		len(got.Files) != 1+len(original[DefaultRepo].Files) {
		t.Fatalf("nested repository = %+v, want config.json plus the seeded files under weights/", got)
	}

	// A link whose target is gone is an incomplete snapshot: refused, by name.
	if err := os.Symlink(filepath.Join(dir, "missing.safetensors"), filepath.Join(nested, "gone.safetensors")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadRepositories(filepath.Dir(filepath.Dir(nested))); err == nil || !strings.Contains(err.Error(), "gone.safetensors") {
		t.Fatalf("a dangling link = %v, want the repository refused naming it", err)
	}
}

func TestLoginCrossesARedirectOnTheSameHostname(t *testing.T) {
	root := t.TempDir()
	if _, err := seed(root); err != nil {
		t.Fatal(err)
	}
	repos, err := loadRepositories(root)
	if err != nil {
		t.Fatal(err)
	}
	h := &hub{repos: repos, tokens: map[string]bool{"hf_valid": true}}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	lfs := httptest.NewServer(h)
	t.Cleanup(lfs.Close)
	h.lfsBase = lfs.URL
	shard := repos[DefaultRepo].byPath["model-00001-of-00002.safetensors"]
	// Go's client carries Authorization to the second port of the same
	// hostname, as real clients do; the object is served regardless.
	resp, body := get(t, srv.Client(), http.MethodGet, srv.URL+"/"+DefaultRepo+"/resolve/main/"+shard.Path, map[string]string{"Authorization": "Bearer hf_valid"})
	if resp.StatusCode != http.StatusOK || int64(len(body)) != shard.Size {
		t.Fatalf("authenticated LFS download = %d with %d bytes, want 200 with %d", resp.StatusCode, len(body), shard.Size)
	}
}
