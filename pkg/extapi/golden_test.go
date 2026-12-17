package extapi

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// goldenRoot holds the frozen wire corpus, one directory per kind and
// version: <kind>/v<N>/valid/*.json decode, validate and re-encode byte for
// byte; <kind>/v<N>/invalid/<CODE>/*.json fail with exactly CODE. An invalid
// file named "<field>--<rule>[--note]" must also fail at that field (and
// rule, where the code has one); "_root" is the empty field.
//
// A golden states what the reader of its version does; later readers keep
// accepting what it accepted and keep refusing what it refused. So every
// file is read by the reader of its version and by every later one: a valid
// file stays valid byte for byte, and an invalid one fails with the same
// code and field, unless goldenLaterReadings names the exact failure a later
// reader gives instead (docs/reference/plugin-protocol.md, ADR 0101).
const goldenRoot = "testdata/golden"

// goldenSums lists the SHA-256 of every golden file. It may only grow: a
// released golden is never edited or removed (scripts/check_architecture.sh
// also compares it with the merge base). A changed wire format is a new
// version with its own directory, never an edit.
const goldenSums = goldenRoot + "/SHA256SUMS"

var goldenDecoders = map[string]func([]byte) (any, error){
	"manifest":              func(b []byte) (any, error) { return DecodeManifest(b) },
	"publisher_cert":        func(b []byte) (any, error) { return DecodePublisherCert(b) },
	"trust_update":          func(b []byte) (any, error) { return DecodeTrustUpdate(b) },
	"crl":                   func(b []byte) (any, error) { return DecodeCRL(b) },
	"index":                 func(b []byte) (any, error) { return DecodeIndex(b) },
	"envelope":              func(b []byte) (any, error) { return DecodeEnvelope(b) },
	"handshake_request":     func(b []byte) (any, error) { return DecodeHandshakeRequest(b) },
	"handshake_response":    func(b []byte) (any, error) { return DecodeHandshakeResponse(b) },
	"health":                func(b []byte) (any, error) { return DecodeHealth(b) },
	"error":                 func(b []byte) (any, error) { return DecodeWireError(b) },
	"state_push":            func(b []byte) (any, error) { return DecodeStatePush(b) },
	"state_ack":             func(b []byte) (any, error) { return DecodeStateAck(b) },
	"node_identity_request": func(b []byte) (any, error) { return DecodeNodeIdentityRequest(b) },
	"node_identity_answer":  func(b []byte) (any, error) { return DecodeNodeIdentityAnswer(b) },
	"nodes_page":            func(b []byte) (any, error) { return DecodeNodesPage(b) },
	"host_identity_request": func(b []byte) (any, error) { return DecodeHostIdentityRequest(b) },
	"host_identity_answer":  func(b []byte) (any, error) { return DecodeHostIdentityAnswer(b) },
	KindAvailability:        tableDecoder(KindAvailability),
	KindFleetCapacity:       tableDecoder(KindFleetCapacity),
	KindNodeHolds:           tableDecoder(KindNodeHolds),
	KindBanners:             tableDecoder(KindBanners),
	KindAttestations:        tableDecoder(KindAttestations),
	"principal":             func(b []byte) (any, error) { return DecodePrincipal(b) },
	"clock_correction":      func(b []byte) (any, error) { return DecodeClockCorrection(b) },
	"clock_corrected":       func(b []byte) (any, error) { return DecodeClockCorrected(b) },
	"host_meta":             func(b []byte) (any, error) { return DecodeHostMeta(b) },
	"pushed_state":          func(b []byte) (any, error) { return DecodePushedState(b) },
	"key_request":           func(b []byte) (any, error) { return DecodeKeyRequest(b) },
	"derived_key":           func(b []byte) (any, error) { return DecodeDerivedKey(b) },
}

func tableDecoder(kind string) func([]byte) (any, error) {
	return func(b []byte) (any, error) { return DecodeTable(kind, 1, b) }
}

// goldenCurrentVersion is, per kind, the version goldenDecoders reads; a
// kind not listed is at version 1.
var goldenCurrentVersion = map[string]int{
	"manifest": ManifestSchema2,
}

// goldenEarlierReaders are, per kind, readers of each version before the
// current one, as a release that read no further read: version N's reader
// refuses version N+1 by version.
var goldenEarlierReaders = map[string]map[int]func([]byte) (any, error){
	"manifest": {
		ManifestSchema: func(b []byte) (any, error) { return decodeManifestUpTo(b, ManifestSchema) },
	},
}

// goldenTooNew is, per kind with an earlier reader, the code with which an
// earlier reader refuses a later version's valid golden.
var goldenTooNew = map[string]string{
	"manifest": ErrorManifestTooNew,
}

// goldenLaterReading is the exact failure a later reader gives for an
// invalid golden of an earlier version when it is not the golden's own: a
// *_TOO_NEW file whose version that reader can read fails on its content.
type goldenLaterReading struct {
	code, field string
}

// goldenLaterReadings: per golden (path under goldenRoot) and reader
// version, the failure that reader gives instead of the golden's code. Every
// entry must name a file, a later reader and a different failure.
var goldenLaterReadings = map[string]map[int]goldenLaterReading{
	"manifest/v1/invalid/PLUGIN_MANIFEST_TOO_NEW/schema2.json": {
		ManifestSchema2: {code: ErrorWireUnknownField, field: "policies"},
	},
}

// goldenReader is one reader of a kind's goldens.
type goldenReader struct {
	version int
	decode  func([]byte) (any, error)
}

func goldenVersion(kind string) int {
	if v, ok := goldenCurrentVersion[kind]; ok {
		return v
	}
	return 1
}

// goldenReadersFrom is every reader of kind at version from or later, in
// version order: the earlier readers, then the current one.
func goldenReadersFrom(kind string, from int) []goldenReader {
	var out []goldenReader
	for v, decode := range goldenEarlierReaders[kind] {
		if v >= from {
			out = append(out, goldenReader{v, decode})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return append(out, goldenReader{goldenVersion(kind), goldenDecoders[kind]})
}

// goldenVersionDirs is the version directories of kind, in version order.
func goldenVersionDirs(t *testing.T, kind string) []int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(goldenRoot, kind))
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, e := range entries {
		n, err := strconv.Atoi(strings.TrimPrefix(e.Name(), "v"))
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "v") || err != nil || n < 1 || "v"+strconv.Itoa(n) != e.Name() {
			t.Errorf("%s/%s: want only version directories v1, v2, ...", kind, e.Name())
			continue
		}
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

func TestGoldenCorpusCoversEveryWireObject(t *testing.T) {
	for kind := range goldenDecoders {
		current := goldenVersion(kind)
		versions := goldenVersionDirs(t, kind)
		for i, v := range versions {
			if v != i+1 || v > current {
				t.Errorf("%s: version directories %v; want v1 to v%d", kind, versions, current)
				break
			}
		}
		for v := 1; v < current; v++ {
			if goldenEarlierReaders[kind][v] == nil {
				t.Errorf("%s: no reader of version %d; its goldens must be read as that version's reader read them", kind, v)
			}
		}
		for v := range goldenEarlierReaders[kind] {
			if v < 1 || v >= current {
				t.Errorf("%s: an earlier reader of version %d, the current one reads %d", kind, v, current)
			}
		}
		if _, ok := goldenTooNew[kind]; (current > 1) != ok {
			t.Errorf("%s: at version %d, a code for a version too new is %v; want one exactly when there is an earlier reader", kind, current, ok)
		}
		for _, sub := range []string{"valid", "invalid"} {
			for _, v := range []int{1, current} {
				dir := filepath.Join(goldenRoot, kind, "v"+strconv.Itoa(v), sub)
				entries, err := os.ReadDir(dir)
				if err != nil || len(entries) == 0 {
					t.Errorf("%s: want golden files (%v)", dir, err)
				}
			}
		}
	}
	for kind := range goldenCurrentVersion {
		if _, ok := goldenDecoders[kind]; !ok {
			t.Errorf("%s: a current version without a decoder", kind)
		}
	}
	dirs, err := os.ReadDir(goldenRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if _, ok := goldenDecoders[d.Name()]; d.IsDir() && !ok {
			t.Errorf("%s: golden directory without a decoder", d.Name())
		}
	}
}

// goldenFiles is every golden of kind at version v under sub ("valid", or
// "invalid/<CODE>").
func goldenFiles(kind string, v int, sub string) []string {
	files, _ := filepath.Glob(filepath.Join(goldenRoot, kind, "v"+strconv.Itoa(v), sub, "*.json"))
	return files
}

func TestGoldenValidFilesRoundTrip(t *testing.T) {
	for kind := range goldenDecoders {
		for _, v := range goldenVersionDirs(t, kind) {
			for _, file := range goldenFiles(kind, v, "valid") {
				raw, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				for _, reader := range goldenReadersFrom(kind, v) {
					t.Run(fmt.Sprintf("%s/read_by_v%d", file, reader.version), func(t *testing.T) {
						if !IsCanonical(raw) {
							t.Fatalf("golden file is not canonical JSON")
						}
						got, err := reader.decode(raw)
						if err != nil {
							t.Fatalf("decode: %v (%s)", err, CodeOf(err))
						}
						again, err := Marshal(got)
						if err != nil {
							t.Fatalf("marshal: %v", err)
						}
						if !bytes.Equal(again, raw) {
							t.Fatalf("re-encoding differs:\n got %s\nwant %s", again, raw)
						}
					})
				}
			}
		}
	}
}

// TestGoldenValidFilesAreTooNewForEarlierReaders reads each valid golden
// with every reader of an earlier version: each refuses it by version, as
// the release it stands for did.
func TestGoldenValidFilesAreTooNewForEarlierReaders(t *testing.T) {
	for kind, readers := range goldenEarlierReaders {
		for _, v := range goldenVersionDirs(t, kind) {
			for _, file := range goldenFiles(kind, v, "valid") {
				raw, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				for known, decode := range readers {
					if known >= v {
						continue
					}
					t.Run(fmt.Sprintf("%s/read_by_v%d", file, known), func(t *testing.T) {
						_, err := decode(raw)
						e := goldenFailure(t, err, goldenTooNew[kind])
						if e.Params["version"] != v || e.Params["known"] != known {
							t.Fatalf("params %v, want version %d and known %d", e.Params, v, known)
						}
					})
				}
			}
		}
	}
}

func TestGoldenInvalidFilesFailWithTheirCode(t *testing.T) {
	for kind := range goldenDecoders {
		for _, v := range goldenVersionDirs(t, kind) {
			codes, _ := os.ReadDir(filepath.Join(goldenRoot, kind, "v"+strconv.Itoa(v), "invalid"))
			for _, codeDir := range codes {
				code := codeDir.Name()
				for _, file := range goldenFiles(kind, v, filepath.Join("invalid", code)) {
					raw, err := os.ReadFile(file)
					if err != nil {
						t.Fatal(err)
					}
					rel := goldenPath(file)
					for _, reader := range goldenReadersFrom(kind, v) {
						t.Run(fmt.Sprintf("%s/read_by_v%d", file, reader.version), func(t *testing.T) {
							_, err := reader.decode(raw)
							if later, ok := goldenLaterReadings[rel][reader.version]; ok && reader.version > v {
								e := goldenFailure(t, err, later.code)
								if got := e.Params["field"]; got != later.field {
									t.Fatalf("field %v, want %q (%v)", got, later.field, e)
								}
								return
							}
							checkGoldenParams(t, file, goldenFailure(t, err, code))
						})
					}
				}
			}
		}
	}
}

// TestGoldenLaterReadingsAreNeeded keeps goldenLaterReadings to entries
// that name a golden, a later reader of its kind and a failure other than
// the golden's own: a stale entry would let a reader drift unseen.
func TestGoldenLaterReadingsAreNeeded(t *testing.T) {
	for rel, byReader := range goldenLaterReadings {
		parts := strings.Split(rel, "/")
		if len(parts) != 5 || parts[2] != "invalid" {
			t.Errorf("%s: want <kind>/v<N>/invalid/<CODE>/<file>.json", rel)
			continue
		}
		kind, code := parts[0], parts[3]
		v, err := strconv.Atoi(strings.TrimPrefix(parts[1], "v"))
		if err != nil {
			t.Errorf("%s: %v", rel, err)
			continue
		}
		raw, err := os.ReadFile(filepath.Join(goldenRoot, rel))
		if err != nil {
			t.Errorf("%s: %v", rel, err)
			continue
		}
		readers := map[int]func([]byte) (any, error){}
		for _, r := range goldenReadersFrom(kind, v+1) {
			readers[r.version] = r.decode
		}
		for version, want := range byReader {
			decode, ok := readers[version]
			if !ok || version <= v {
				t.Errorf("%s: no later reader of version %d", rel, version)
				continue
			}
			if want.code == code {
				t.Errorf("%s: reader %d gives the golden's own code %s; drop the entry", rel, version, code)
			}
			if _, err := decode(raw); err == nil || CodeOf(err) != want.code {
				t.Errorf("%s: reader %d gives %v, the entry says %s", rel, version, err, want.code)
			}
		}
	}
}

// goldenFailure is err as the *Error a golden expects, with code.
func goldenFailure(t *testing.T, err error, code string) *Error {
	t.Helper()
	if err == nil {
		t.Fatalf("decoded; want %s", code)
	}
	e, ok := err.(*Error)
	if !ok {
		t.Fatalf("error %T %v is not *Error", err, err)
	}
	if e.Code != code {
		t.Fatalf("code %s (%v), want %s", e.Code, e, code)
	}
	return e
}

// goldenPath is file's path under goldenRoot, with forward slashes.
func goldenPath(file string) string {
	rel, _ := filepath.Rel(goldenRoot, file)
	return filepath.ToSlash(rel)
}

func checkGoldenParams(t *testing.T, file string, e *Error) {
	t.Helper()
	name := strings.TrimSuffix(filepath.Base(file), ".json")
	parts := strings.Split(name, "--")
	if len(parts) < 2 {
		return
	}
	field := parts[0]
	if field == "_root" {
		field = ""
	}
	if got := e.Params["field"]; got != field {
		t.Fatalf("field %v, want %q (%v)", got, field, e)
	}
	if rule, ok := e.Params["rule"]; ok && rule != parts[1] {
		t.Fatalf("rule %v, want %q (%v)", rule, parts[1], e)
	}
}

func TestGoldenSumsOnlyGrow(t *testing.T) {
	listed := readGoldenSums(t)
	for path, sum := range listed {
		raw, err := os.ReadFile(filepath.Join(goldenRoot, path))
		if err != nil {
			t.Errorf("%s: released golden removed (%v); a wire change is a new version, never an edit", path, err)
			continue
		}
		if got := sha256Hex(raw); got != sum {
			t.Errorf("%s: released golden edited (sha256 %s, released %s); add a new version instead", path, got, sum)
		}
	}
	var missing []string
	_ = filepath.WalkDir(goldenRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".json") {
			return err
		}
		rel, _ := filepath.Rel(goldenRoot, p)
		rel = filepath.ToSlash(rel)
		if _, ok := listed[rel]; !ok {
			raw, _ := os.ReadFile(p)
			missing = append(missing, fmt.Sprintf("%s  %s", sha256Hex(raw), rel))
		}
		return nil
	})
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Errorf("golden files not in %s; append these lines:\n%s", goldenSums, strings.Join(missing, "\n"))
	}
}

func readGoldenSums(t *testing.T) map[string]string {
	t.Helper()
	f, err := os.Open(goldenSums)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		sum, path, ok := strings.Cut(sc.Text(), "  ")
		if !ok || len(sum) != 64 {
			t.Fatalf("%s: malformed line %q", goldenSums, sc.Text())
		}
		if _, dup := out[path]; dup {
			t.Fatalf("%s: %s listed twice", goldenSums, path)
		}
		out[path] = sum
	}
	return out
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
