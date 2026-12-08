package udocker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/runtime"
	"gpuworks.ai/gpuworks/internal/agent/runtime/udocker/native"
)

// fakeUdockerCLI is the udocker 1.3.17 CLI as far as `pull`, `images` and
// `create` go, with the registry replaced by a directory of manifests
// (<registry>/<repo>/<reference>). The reference handling is udocker's own:
// cli.py _check_imagespec splits at the first "@", else at the first ":", else
// takes "latest", and the whole spec must match docker.py is_repo_name
// ([a-zA-Z0-9][a-zA-Z0-9-_./:]+, no "@") or, for pull, is_layer_name
// ([a-zA-Z0-9]+@[a-z0-9]+:[a-z0-9]+, no "/"). A pulled image is stored in
// repos/<repo>/<tag>/manifest and listed as <repo>:<tag>; create refuses an
// image that is not stored there ("imagerepo is invalid") and otherwise
// leaves containers/<id>/ROOT with containers/<name> linking to it.
const fakeUdockerCLI = `#!/bin/sh
printf '%s\n' "$*" >> "$CALLS"
[ "$1" = --allow-root ] && shift
cmd=$1; shift
split() {
  case "$1" in
  *@*) repo=${1%%@*}; tag=${1#*@} ;;
  *:*) repo=${1%%:*}; tag=${1#*:} ;;
  *) repo=$1; tag=latest ;;
  esac
}
is_repo_name() { printf '%s' "$1" | grep -Eq '^[a-zA-Z0-9][a-zA-Z0-9_./:-]+$'; }
is_layer_name() { printf '%s' "$1" | grep -Eq '^[a-zA-Z0-9]+@[a-z0-9]+:[a-z0-9]+$'; }
case "$cmd" in
--version) echo "udocker 1.3.17" ;;
pull)
  spec=$1; split "$spec"
  if ! is_repo_name "$spec" && ! is_layer_name "$spec"; then
    echo "Error: must specify image:tag or repository/image:tag" >&2; exit 1
  fi
  src="$REGISTRY/$repo/$tag"
  if [ ! -f "$src" ]; then
    echo "Error: pulling manifest:" >&2; echo "Error: no files downloaded" >&2; exit 1
  fi
  mkdir -p "$UDOCKER_DIR/repos/$repo/$tag" || exit 1
  cp "$src" "$UDOCKER_DIR/repos/$repo/$tag/manifest" || exit 1
  echo "Info: downloading layer sha256:..." ;;
images)
  echo REPOSITORY
  [ -d "$UDOCKER_DIR/repos" ] || exit 0
  (cd "$UDOCKER_DIR/repos" && find . -name manifest) | sed 's|^\./||; s|/manifest$||' |
    while read -r p; do echo "${p%/*}:${p##*/}    ."; done ;;
create)
  name=${1#--name=}; spec=$2
  if ! is_repo_name "$spec"; then
    echo "Error: must specify image:tag or repository/image:tag" >&2; exit 1
  fi
  split "$spec"
  if [ ! -f "$UDOCKER_DIR/repos/$repo/$tag/manifest" ]; then
    echo "Error: create container: imagerepo is invalid" >&2; exit 1
  fi
  id=0b0c0d0e-0000-0000-0000-000000000001
  root="$UDOCKER_DIR/containers/$id/ROOT"
  mkdir -p "$root/bin" "$root/etc" "$root/root" || exit 1
  printf '#!' > "$root/bin/sh"; chmod 755 "$root/bin/sh"
  echo 'root:x:0:0:root:/root:/bin/sh' > "$root/etc/passwd"
  echo '{"config":{"Cmd":["/bin/sh"]}}' > "$UDOCKER_DIR/containers/$id/container.json"
  ln -s "$id" "$UDOCKER_DIR/containers/$name" || exit 1
  echo "$id" ;;
*) echo ok ;;
esac
`

// quayRepoName is the repository grammar quay.io's token endpoint decodes; a
// tag left in the name does not match it.
var quayRepoName = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*$`)

// quayLikeRegistry serves one repository, team/app, the way quay.io answers an
// anonymous pull: /v2/ challenges for a bearer token; the token endpoint
// refuses a scope whose repository does not decode (400 INVALID_REQUEST, which
// is what "repository:team/app:v1:pull" gets); and a manifest or blob request
// without a token for this repository, or for a repository that does not
// exist (a path such as /v2/team/app:v1/manifests/...), is 401 UNAUTHORIZED
// with a challenge naming the scope. A manifest is served with its
// Docker-Content-Digest, as quay.io sends it. manifests maps a reference (tag or
// digest) to a manifest body; blobs maps a digest to its content.
func quayLikeRegistry(t *testing.T, manifests, blobs map[string][]byte) *httptest.Server {
	t.Helper()
	const repo, token = "team/app", "anonymous-team-app"
	var server *httptest.Server
	unauthorized := func(w http.ResponseWriter, scopeRepo string) {
		challenge := `Bearer realm="` + server.URL + `/v2/auth",service="registry.example"`
		if scopeRepo != "" {
			challenge += `,scope="repository:` + url.QueryEscape(scopeRepo) + `:pull"`
		}
		w.Header().Set("Www-Authenticate", challenge)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"errors":[{"code":"UNAUTHORIZED","detail":{},"message":"access to the requested resource is not authorized"}]}`))
	}
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorized := r.Header.Get("Authorization") == "Bearer "+token
		path := r.URL.Path
		switch {
		case path == "/v2/auth":
			scope := r.URL.Query().Get("scope")
			name, ok := strings.CutPrefix(scope, "repository:")
			if ok {
				name, ok = strings.CutSuffix(name, ":pull")
			}
			if !ok || !quayRepoName.MatchString(name) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"errors":[{"code":"INVALID_REQUEST","detail":{},"message":"Unable to decode repository and actions: ` + scope + `"}]}`))
				return
			}
			issued := "anonymous-" + strings.ReplaceAll(name, "/", "-")
			_ = json.NewEncoder(w).Encode(map[string]any{"token": issued})
		case path == "/v2/":
			if !authorized {
				unauthorized(w, "")
			}
		case strings.HasPrefix(path, "/v2/"+repo+"/manifests/") && authorized:
			body, ok := manifests[strings.TrimPrefix(path, "/v2/"+repo+"/manifests/")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"errors":[{"code":"MANIFEST_UNKNOWN","detail":{},"message":"manifest unknown"}]}`))
				return
			}
			w.Header().Set("Content-Type", "application/vnd.docker.distribution.manifest.v2+json")
			w.Header().Set("Docker-Content-Digest", sha256Digest(body))
			_, _ = w.Write(body)
		case strings.HasPrefix(path, "/v2/"+repo+"/blobs/") && authorized:
			body, ok := blobs[strings.TrimPrefix(path, "/v2/"+repo+"/blobs/")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
		default:
			name, _, _ := strings.Cut(strings.TrimPrefix(path, "/v2/"), "/manifests/")
			name, _, _ = strings.Cut(name, "/blobs/")
			unauthorized(w, name)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// registryClient is a native registry client for which every registry host
// is the test server, reached without a proxy and without verifying its
// self-signed certificate, as GPUWORKS_INSECURE_REGISTRIES would allow.
func registryClient(server *httptest.Server) *native.Client {
	client := native.NewClient()
	client.Insecure = func(string) bool { return true }
	transport := client.HTTP.Transport.(*http.Transport)
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	return client
}

func sha256Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// testImage is a one-layer image whose layer holds etc/model ("ok"), and the
// manifest that names it.
type testImage struct {
	manifest []byte
	digest   string
	blobs    map[string][]byte
}

func newTestImage(t *testing.T, model string) testImage {
	t.Helper()
	var layer bytes.Buffer
	gz := gzip.NewWriter(&layer)
	tw := tar.NewWriter(gz)
	for _, h := range []*tar.Header{
		{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "etc/model", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(model))},
	} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tw.Write([]byte(model)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	config := []byte(`{"architecture":"amd64","os":"linux","config":{"Cmd":["/bin/sh"]}}`)
	manifest, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.docker.distribution.manifest.v2+json",
		"config":        map[string]any{"mediaType": "application/vnd.docker.container.image.v1+json", "digest": sha256Digest(config), "size": len(config)},
		"layers":        []map[string]any{{"mediaType": "application/vnd.docker.image.rootfs.diff.tar.gzip", "digest": sha256Digest(layer.Bytes()), "size": layer.Len()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return testImage{
		manifest: manifest,
		digest:   sha256Digest(manifest),
		blobs:    map[string][]byte{sha256Digest(config): config, sha256Digest(layer.Bytes()): layer.Bytes()},
	}
}

// digestPullFixture is a driver in runveil mode (the default launcher) on
// registry.example/team/app. With cli set it pulls and creates through the
// fake udocker CLI, as GPUWORKS_UDOCKER_DISABLE_NATIVE does, and the CLI's
// registry directory holds cliManifests; otherwise the native pipeline pulls
// from the registry server. Either way a pinned digest is resolved against
// the server.
type digestPullFixture struct {
	driver *Driver
	calls  string
}

func newDigestPullFixture(t *testing.T, server *httptest.Server, cli bool, cliManifests map[string][]byte) digestPullFixture {
	t.Helper()
	t.Setenv(launcherEnv, "runveil")
	base := t.TempDir()
	calls := filepath.Join(base, "calls")
	d := New(base)
	d.provisioned = true
	d.embeddedBundle = false
	d.bundleDir = ""
	d.pinResolver = registryClient(server)
	if cli {
		t.Setenv(disableNativeEnv, "1")
		registry := filepath.Join(base, "registry", "registry.example", "team", "app")
		if err := os.MkdirAll(registry, 0o755); err != nil {
			t.Fatal(err)
		}
		for reference, body := range cliManifests {
			if err := os.WriteFile(filepath.Join(registry, reference), body, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("CALLS", calls)
		t.Setenv("REGISTRY", filepath.Join(base, "registry"))
		stub := filepath.Join(base, "udocker-cli") // base/udocker is the driver's UDOCKER_DIR
		if err := os.WriteFile(stub, []byte(fakeUdockerCLI), 0o755); err != nil {
			t.Fatal(err)
		}
		d.udockerExe = stub
	} else {
		t.Setenv(disableNativeEnv, "")
		engine := native.NewEngine(d.udockerDir, nil)
		engine.Client = registryClient(server)
		d.nativeOnce.Do(func() { d.native = engine })
		t.Cleanup(engine.WaitBackground)
	}
	for _, dir := range []string{d.stateDir, filepath.Join(d.udockerDir, "containers")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return digestPullFixture{driver: d, calls: calls}
}

// cliCalls are the udocker CLI invocations of one command, arguments after it.
func (f digestPullFixture) cliCalls(t *testing.T, command string) []string {
	t.Helper()
	data, err := os.ReadFile(f.calls)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if rest, ok := strings.CutPrefix(line, "--allow-root "+command+" "); ok {
			out = append(out, rest)
		}
	}
	return out
}

// Every pinned spelling, on both udocker image paths, pulls the pinned
// content, passes the pinned-manifest check and creates a container. The
// digest alone decides what is pulled: a digest-only reference is not
// completed to :latest (GWKS-872), and a tag in front of the digest is
// neither left in the repository name (the native pipeline asked quay.io for
// "team/app:v1") nor pulled in the digest's place, so a tag moved since the
// pin ("latest" below) does not block the image.
func TestPinnedReferencesPullVerifyAndCreateOnBothImagePaths(t *testing.T) {
	pinned := newTestImage(t, "ok")
	moved := newTestImage(t, "moved")
	manifests := map[string][]byte{pinned.digest: pinned.manifest, "v1": pinned.manifest, "latest": moved.manifest}
	server := quayLikeRegistry(t, manifests, pinned.blobs)
	cliImage := "registry.example/team/app:" + pinned.digest
	for _, path := range []string{"cli", "native"} {
		for _, image := range []string{
			"registry.example/team/app@" + pinned.digest,
			"registry.example/team/app:v1@" + pinned.digest,
			"registry.example/team/app:latest@" + pinned.digest,
		} {
			t.Run(path+"/"+strings.TrimPrefix(image, "registry.example/team/app"), func(t *testing.T) {
				f := newDigestPullFixture(t, server, path == "cli", manifests)
				d := f.driver
				ctx := context.Background()
				if err := d.PullImage(ctx, image, nil); err != nil {
					t.Fatalf("PullImage: %v", err)
				}
				present, err := d.ImageExists(ctx, image)
				if err != nil || !present {
					t.Fatalf("ImageExists = %v, %v; want true after a verified pull", present, err)
				}
				// Hygon is a domestic spec: no NVIDIA setup, so the test does
				// not depend on the host's driver libraries.
				spec := runtime.WorkloadSpec{Name: "demo", Image: image, Env: map[string]string{"HYGON_VISIBLE_DEVICES": "0"}}
				if err := d.Prepare(ctx, spec); err != nil {
					t.Fatalf("Prepare: %v", err)
				}
				root := filepath.Join(d.containerDir("demo"), "ROOT")
				if path == "cli" {
					if got := f.cliCalls(t, "pull"); len(got) != 1 || got[0] != cliImage {
						t.Fatalf("udocker pull got %q, want [%s]", got, cliImage)
					}
					if got := f.cliCalls(t, "create"); len(got) != 1 || got[0] != "--name=demo "+cliImage {
						t.Fatalf("udocker create got %q, want [--name=demo %s]", got, cliImage)
					}
				} else if body, err := os.ReadFile(filepath.Join(root, "etc", "model")); err != nil || string(body) != "ok" {
					t.Fatalf("rootfs etc/model = %q, %v; want the pinned layer's ok", body, err)
				}
				if hosts, err := os.ReadFile(filepath.Join(root, "etc", "hosts")); err != nil || !strings.Contains(string(hosts), "127.0.0.1 localhost") {
					t.Fatalf("rootfs fixups not applied: %q %v", hosts, err)
				}
			})
		}
	}
}

// The pinned-manifest check stays the gate on the CLI path: content the CLI
// fetched for the digest that is not the pinned manifest (a mirror serving
// something else) leaves no verified image, and no container is created.
func TestCLIPullRejectsContentThatIsNotThePinnedManifest(t *testing.T) {
	pinned := newTestImage(t, "ok")
	moved := newTestImage(t, "moved")
	server := quayLikeRegistry(t, map[string][]byte{pinned.digest: pinned.manifest}, pinned.blobs)
	f := newDigestPullFixture(t, server, true, map[string][]byte{pinned.digest: moved.manifest})
	image := "registry.example/team/app@" + pinned.digest
	ctx := context.Background()
	err := f.driver.PullImage(ctx, image, nil)
	if err == nil || !strings.Contains(err.Error(), "does not match pinned manifest") {
		t.Fatalf("PullImage = %v, want a pinned-manifest mismatch", err)
	}
	if present, err := f.driver.ImageExists(ctx, image); err != nil || present {
		t.Fatalf("ImageExists = %v, %v; want false for unverified content", present, err)
	}
	spec := runtime.WorkloadSpec{Name: "demo", Image: image, Env: map[string]string{"HYGON_VISIBLE_DEVICES": "0"}}
	if err := f.driver.Prepare(ctx, spec); err == nil || !strings.Contains(err.Error(), "not been verified") {
		t.Fatalf("Prepare = %v, want the unverified image refused", err)
	}
	if got := f.cliCalls(t, "create"); len(got) != 0 {
		t.Fatalf("udocker create ran for an unverified image: %q", got)
	}
}

func TestUdockerCLIImageWritesTheDigestInTheTagPosition(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct {
		image, want string
		pinned      bool
	}{
		{"quay.io/ascend/vllm-ascend@" + digest, "quay.io/ascend/vllm-ascend:" + digest, true},
		{"quay.io/ascend/vllm-ascend:v0.9.1@" + digest, "quay.io/ascend/vllm-ascend:" + digest, true},
		{"registry.example:5000/team/app@" + digest, "registry.example:5000/team/app:" + digest, true},
		{"registry.example:5000/team/app:v1@" + digest, "registry.example:5000/team/app:" + digest, true},
		{" ubuntu@" + digest + " ", "ubuntu:" + digest, true},
		{"quay.io/ascend/vllm-ascend:v0.9.1", "quay.io/ascend/vllm-ascend:v0.9.1", false},
		{"quay.io/ascend/vllm-ascend@md5:abc", "quay.io/ascend/vllm-ascend@md5:abc", false},
	} {
		got, pinned := udockerCLIImage(tc.image)
		if got != tc.want || pinned != tc.pinned {
			t.Errorf("udockerCLIImage(%q) = %q, %v; want %q, %v", tc.image, got, pinned, tc.want, tc.pinned)
		}
	}
}
