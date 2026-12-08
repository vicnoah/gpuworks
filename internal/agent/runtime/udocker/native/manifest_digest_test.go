package native

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func digestOfBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// mirrorRegistry serves team/img with manifests keyed by the reference asked
// for. A registry is content addressed, so manifests[d] hashes to d; a mirror
// that is out of step, or something in front of the registry, can still
// answer a digest with other content, which is what these tests set up.
func mirrorRegistry(t *testing.T, manifests map[string][]byte, mediaTypes map[string]string, blobs map[string][]byte) *httptest.Server {
	t.Helper()
	return mirrorRegistryWithDigests(t, manifests, mediaTypes, blobs, nil)
}

// mirrorRegistryWithDigests is mirrorRegistry whose manifest responses carry
// Docker-Content-Digest: contentDigests[reference] when set, else the digest
// of the body served, as a registry states it; "" leaves the header out.
func mirrorRegistryWithDigests(t *testing.T, manifests map[string][]byte, mediaTypes map[string]string, blobs map[string][]byte, contentDigests map[string]string) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v2/")
		switch {
		case path == "":
		case strings.HasPrefix(path, "team/img/manifests/"):
			reference := strings.TrimPrefix(path, "team/img/manifests/")
			body, ok := manifests[reference]
			if !ok {
				http.Error(w, `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`, http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", mediaTypes[reference])
			stated, ok := contentDigests[reference]
			if !ok {
				stated = digestOfBytes(body)
			}
			if stated != "" {
				w.Header().Set("Docker-Content-Digest", stated)
			}
			_, _ = w.Write(body)
		case strings.HasPrefix(path, "team/img/blobs/"):
			body, ok := blobs[strings.TrimPrefix(path, "team/img/blobs/")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func mirrorEngine(t *testing.T, server *httptest.Server) *Engine {
	t.Helper()
	engine := &Engine{Layout: Layout{Dir: t.TempDir()}, Client: NewClientForPlatform("linux", "amd64"), Workers: 2}
	engine.Client.HTTP = server.Client()
	t.Cleanup(engine.WaitBackground)
	return engine
}

// imageManifest is a one-layer manifest and the blobs it names.
func imageManifest(t *testing.T, body string) ([]byte, map[string][]byte) {
	t.Helper()
	layer := buildLayer(t, true, []entry{{name: "etc/model", body: body}})
	config := []byte(`{"architecture":"amd64","os":"linux"}`)
	manifest, err := json.Marshal(Manifest{
		SchemaVersion: 2,
		MediaType:     "application/vnd.docker.distribution.manifest.v2+json",
		Config:        Descriptor{MediaType: "application/vnd.docker.container.image.v1+json", Digest: digestOfBytes(config), Size: int64(len(config))},
		Layers:        []Descriptor{{MediaType: "application/vnd.docker.image.rootfs.diff.tar.gzip", Digest: digestOfBytes(layer), Size: int64(len(layer))}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return manifest, map[string][]byte{digestOfBytes(config): config, digestOfBytes(layer): layer}
}

const dockerManifestType = "application/vnd.docker.distribution.manifest.v2+json"

// A digest reference names exact content. The pinned manifest is pulled and
// registered; when the registry answers the digest with another manifest, the
// pull fails and registers nothing, even though every blob that other
// manifest names is intact (GWKS-875).
func TestPullByDigestRequiresTheManifestToHashToIt(t *testing.T) {
	pinned, pinnedBlobs := imageManifest(t, "pinned")
	other, otherBlobs := imageManifest(t, "other")
	digest := digestOfBytes(pinned)
	blobs := map[string][]byte{}
	for d, b := range pinnedBlobs {
		blobs[d] = b
	}
	for d, b := range otherBlobs {
		blobs[d] = b
	}

	t.Run("matching", func(t *testing.T) {
		server := mirrorRegistry(t, map[string][]byte{digest: pinned}, map[string]string{digest: dockerManifestType}, blobs)
		engine := mirrorEngine(t, server)
		image := strings.TrimPrefix(server.URL, "https://") + "/team/img@" + digest
		if err := engine.Pull(context.Background(), image, nil); err != nil {
			t.Fatalf("Pull: %v", err)
		}
		if !engine.HasImage(image) {
			t.Fatal("pinned image not registered")
		}
	})
	t.Run("other content", func(t *testing.T) {
		server := mirrorRegistry(t, map[string][]byte{digest: other}, map[string]string{digest: dockerManifestType}, blobs)
		engine := mirrorEngine(t, server)
		image := strings.TrimPrefix(server.URL, "https://") + "/team/img@" + digest
		err := engine.Pull(context.Background(), image, nil)
		if !errors.Is(err, errManifestMismatch) {
			t.Fatalf("Pull = %v, want a manifest digest mismatch", err)
		}
		if engine.HasImage(image) {
			t.Fatal("content that is not the pinned manifest was registered under its digest")
		}
	})
}

// The platform entry of an index is a digest too: the per-platform manifest
// the registry returns for it must hash to that entry.
func TestPullThroughAnIndexRequiresThePlatformManifestToHashToItsEntry(t *testing.T) {
	pinned, blobs := imageManifest(t, "pinned")
	other, otherBlobs := imageManifest(t, "other")
	for d, b := range otherBlobs {
		blobs[d] = b
	}
	entry := digestOfBytes(pinned)
	index, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests": []map[string]any{{
			"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": entry, "size": len(pinned),
			"platform": map[string]string{"os": "linux", "architecture": "amd64"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	indexDigest := digestOfBytes(index)
	types := map[string]string{indexDigest: "application/vnd.oci.image.index.v1+json", entry: dockerManifestType}

	server := mirrorRegistry(t, map[string][]byte{indexDigest: index, entry: other}, types, blobs)
	engine := mirrorEngine(t, server)
	image := strings.TrimPrefix(server.URL, "https://") + "/team/img@" + indexDigest
	if err := engine.Pull(context.Background(), image, nil); !errors.Is(err, errManifestMismatch) {
		t.Fatalf("Pull = %v, want a platform manifest digest mismatch", err)
	}
	if engine.HasImage(image) {
		t.Fatal("a platform manifest that is not the index entry was registered")
	}

	server = mirrorRegistry(t, map[string][]byte{indexDigest: index, entry: pinned}, types, blobs)
	engine = mirrorEngine(t, server)
	image = strings.TrimPrefix(server.URL, "https://") + "/team/img@" + indexDigest
	if err := engine.Pull(context.Background(), image, nil); err != nil {
		t.Fatalf("Pull through a matching index: %v", err)
	}
	if !engine.HasImage(image) {
		t.Fatal("image pulled through a matching index not registered")
	}
}

// A tag names no digest in advance, so a tag pull checks the body against the
// digest the registry states for it in Docker-Content-Digest. A body that does
// not hash to it is refused; without the header the body is taken as served
// and the image is known by its hash.
func TestPullByTagChecksTheManifestAgainstTheStatedDigest(t *testing.T) {
	manifest, blobs := imageManifest(t, "pinned")
	other, _ := imageManifest(t, "other")
	types := map[string]string{"v1": dockerManifestType}
	for _, tc := range []struct {
		name   string
		stated string
		ok     bool
	}{
		{"stated digest matches", digestOfBytes(manifest), true},
		{"no stated digest", "", true},
		{"stated digest of other content", digestOfBytes(other), false},
		{"stated digest in another algorithm", "sha512:" + strings.Repeat("0", 128), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := mirrorRegistryWithDigests(t, map[string][]byte{"v1": manifest}, types, blobs, map[string]string{"v1": tc.stated})
			engine := mirrorEngine(t, server)
			image := strings.TrimPrefix(server.URL, "https://") + "/team/img:v1"
			err := engine.Pull(context.Background(), image, nil)
			if !tc.ok {
				if !errors.Is(err, errManifestMismatch) {
					t.Fatalf("Pull = %v, want a manifest digest mismatch", err)
				}
				if engine.HasImage(image) {
					t.Fatal("a manifest that is not the stated digest was registered")
				}
				return
			}
			if err != nil {
				t.Fatalf("Pull: %v", err)
			}
			id, err := engine.Layout.ImageID(ParseRef(image))
			if err != nil || id != digestOfBytes(manifest) {
				t.Fatalf("ImageID = %q, %v; want the digest of the manifest served, %s", id, err, digestOfBytes(manifest))
			}
		})
	}
}
