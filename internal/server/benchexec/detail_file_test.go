package benchexec

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func detailGzip(t *testing.T, lines ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	for _, line := range lines {
		if _, err := zw.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// publishedLines is every line of the gzip stream at path.
func publishedLines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	scanner := bufio.NewScanner(zr)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		out = append(out, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func detailRecord(runID uint, seq, i int) string {
	return fmt.Sprintf(`{"version":1,"run_id":%d,"point_seq":%d,"session_id":"session-%d","turn":1,"planned_turns":1,"attempt":1,"metrics":{"input_tokens":%d}}`, runID, seq, i, i)
}

// Publishing names the bytes by their digest, consumes the staging file,
// keeps the same bytes already published and replaces other bytes under the
// name as a whole (ADR 0095 decision 4).
func TestPublishBenchmarkDetailNamesBytesByDigest(t *testing.T) {
	root := t.TempDir()
	body := detailGzip(t, detailRecord(3, 1, 0))
	staged := DetailStagingPath(root, 3, 1)
	if err := os.WriteFile(staged, body, 0o644); err != nil {
		t.Fatal(err)
	}
	first, err := PublishDetail(root, 3, 1, staged)
	if err != nil {
		t.Fatal(err)
	}
	digest, _ := fileSHA256(first)
	if filepath.Base(first) != "run-3-point-1-"+digest+".jsonl.gz" {
		t.Fatalf("published %q", first)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("publishing took the caller's staging file: %v", err)
	}
	if info, err := os.Stat(first); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("published mode: %v %v", info, err)
	}
	// The same bytes again: the same name, the published file untouched.
	before, _ := os.Stat(first)
	if err := os.WriteFile(staged, body, 0o600); err != nil {
		t.Fatal(err)
	}
	again, err := PublishDetail(root, 3, 1, staged)
	if after, _ := os.Stat(first); err != nil || again != first || !os.SameFile(before, after) {
		t.Fatalf("republished %q err=%v; want the same file %q", again, err, first)
	}
	// Other bytes under the name (a broken earlier write) are replaced.
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(first, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if repaired, err := PublishDetail(root, 3, 1, staged); err != nil || repaired != first {
		t.Fatalf("repaired %q err=%v", repaired, err)
	}
	if got, _ := os.ReadFile(first); !bytes.Equal(got, body) {
		t.Fatal("broken bytes under the published name were not replaced")
	}
	// Different bytes for the same point publish under a different name.
	if err := os.WriteFile(staged, detailGzip(t, detailRecord(3, 1, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if other, err := PublishDetail(root, 3, 1, staged); err != nil || other == first {
		t.Fatalf("other bytes published as %q err=%v", other, err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(root, ".*.publish")); len(leftovers) != 0 {
		t.Fatalf("replacement links left: %v", leftovers)
	}
	if _, err := PublishDetail(root, 3, 1, filepath.Join(root, "absent")); err == nil {
		t.Fatal("publishing a missing staging file succeeded")
	}
}

// A salvaged prefix keeps whole records only, ends in the truncation marker
// and reads as truncated with those records; a stream that does not start
// here (no gzip header) or holds no whole record keeps nothing.
func TestSalvageBenchmarkDetailKeepsWholeRecordsOfAPrefix(t *testing.T) {
	root := t.TempDir()
	var lines []string
	for i := range 400 {
		lines = append(lines, detailRecord(5, 2, i)+strings.Repeat(" ", i%7))
	}
	body := detailGzip(t, lines...)
	staged := DetailStagingPath(root, 5, 2)
	if err := os.WriteFile(staged, body[:len(body)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	salvaged, records, err := SalvageDetail(staged, 1<<20)
	if err != nil || salvaged == "" || records == 0 || records >= len(lines) {
		t.Fatalf("salvaged %q records=%d err=%v", salvaged, records, err)
	}
	if !DetailValid(salvaged, 1<<20) {
		t.Fatal("salvaged prefix is not a whole gzip stream")
	}
	if _, _, staged, temporary := ParseDetailStaging(filepath.Base(salvaged)); staged || !temporary {
		t.Fatalf("salvage temporary %q is not recognised as one", salvaged)
	}
	published, err := PublishDetail(root, 5, 2, salvaged)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(salvaged)
	kept := publishedLines(t, published)
	if len(kept) != records+1 || kept[records] != `{"truncated":true}` || !strings.Contains(kept[records-1], fmt.Sprintf(`"session-%d"`, records-1)) {
		t.Fatalf("published %d lines, want %d records then the truncation marker", len(kept), records)
	}

	for name, bytes := range map[string][]byte{"no header": body[len(body)/2:], "header only": body[:10], "empty": nil} {
		if err := os.WriteFile(staged, bytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if salvaged, records, err := SalvageDetail(staged, 1<<20); err != nil || salvaged != "" || records != 0 {
			t.Fatalf("%s: salvaged %q records=%d err=%v", name, salvaged, records, err)
		}
	}
	if salvaged, _, err := SalvageDetail(filepath.Join(root, "absent"), 1<<20); err != nil || salvaged != "" {
		t.Fatalf("absent staging: %q %v", salvaged, err)
	}
	// The writer's own truncation marker ends the kept records.
	if err := os.WriteFile(staged, detailGzip(t, lines[0], `{"truncated":true}`, lines[1]), 0o600); err != nil {
		t.Fatal(err)
	}
	if marked, records, err := SalvageDetail(staged, 1<<20); err != nil || records != 1 {
		t.Fatalf("records after the marker were kept: %d %v", records, err)
	} else {
		_ = os.Remove(marked) // the caller owns the temporary it publishes
	}
	// Leftover temporaries never stay behind.
	entries, _ := os.ReadDir(root)
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".salvage-") {
			t.Fatalf("temporary left behind: %s", entry.Name())
		}
	}
}

func TestBenchmarkDetailValidChecksTheWholeStream(t *testing.T) {
	root := t.TempDir()
	body := detailGzip(t, detailRecord(1, 1, 0), detailRecord(1, 1, 1))
	for name, tc := range map[string]struct {
		bytes []byte
		limit int64
		want  bool
	}{
		"whole":          {body, 1 << 20, true},
		"no trailer":     {body[:len(body)-8], 1 << 20, false},
		"bad checksum":   {append(append([]byte(nil), body[:len(body)-8]...), 0, 0, 0, 0, 0, 0, 0, 0), 1 << 20, false},
		"no header":      {body[10:], 1 << 20, false},
		"over the limit": {body, 10, false},
	} {
		path := filepath.Join(root, strings.ReplaceAll(name, " ", "-"))
		if err := os.WriteFile(path, tc.bytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := DetailValid(path, tc.limit); got != tc.want {
			t.Fatalf("%s: valid=%v want %v", name, got, tc.want)
		}
	}
	if DetailValid(filepath.Join(root, "absent"), 1<<20) {
		t.Fatal("a missing file is valid")
	}
}

func TestParseBenchmarkDetailStaging(t *testing.T) {
	for name, want := range map[string][4]any{
		".run-12-point-3.partial":            {uint(12), 3, true, false},
		".run-12-point-3.partial.salvage-99": {uint(0), 0, false, true},
		".run-0-point-3.partial":             {uint(0), 0, false, true},
		".run-12-point-0.partial":            {uint(0), 0, false, true},
		".run-012-point-3.partial":           {uint(0), 0, false, true},
		"run-12-point-3.jsonl.gz":            {uint(0), 0, false, false},
		"tokenizer-a.json":                   {uint(0), 0, false, false},
	} {
		run, seq, staged, temporary := ParseDetailStaging(name)
		if got := [4]any{run, seq, staged, temporary}; got != want {
			t.Fatalf("%s: %v want %v", name, got, want)
		}
	}
}

// A staging file that shares its inode with a published name gets its own
// copy before anything is appended, so the published bytes never change.
func TestDetachBenchmarkDetailStagingKeepsPublishedBytes(t *testing.T) {
	root := t.TempDir()
	body := detailGzip(t, detailRecord(4, 1, 0))
	staged := DetailStagingPath(root, 4, 1)
	if err := os.WriteFile(staged, body, 0o600); err != nil {
		t.Fatal(err)
	}
	published, err := PublishDetail(root, 4, 1, staged) // its commit then fails: staged stays linked
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(staged)
	if links, known := fileLinkCount(info); known && links != 2 {
		t.Fatalf("staging has %d names after publication, want 2", links)
	}
	if err := DetachDetailStaging(staged); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(staged, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte("appended"))
	_ = f.Close()
	if got, _ := os.ReadFile(published); !bytes.Equal(got, body) {
		t.Fatal("appending to the staging file changed the published bytes")
	}
	if digest, _ := fileSHA256(published); filepath.Base(published) != "run-4-point-1-"+digest+".jsonl.gz" {
		t.Fatalf("published name no longer names its bytes: %s", published)
	}
	if err := DetachDetailStaging(filepath.Join(root, "absent")); err != nil {
		t.Fatalf("a missing staging file: %v", err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(root, ".*.detach-*")); len(leftovers) != 0 {
		t.Fatalf("temporaries left: %v", leftovers)
	}
}

func TestIsPublishedBenchmarkDetailName(t *testing.T) {
	digest := strings.Repeat("0f", 32)
	for name, want := range map[string]bool{
		"run-3-point-1-" + digest + ".jsonl.gz":                  true,
		"run-3-point-1.jsonl.gz":                                 false,
		"run-3-point-1-" + digest[:62] + ".jsonl.gz":             false,
		"run-3-point-1-" + strings.ToUpper(digest) + ".jsonl.gz": false,
		"run-03-point-1-" + digest + ".jsonl.gz":                 false,
		"run-0-point-1-" + digest + ".jsonl.gz":                  false,
		".run-3-point-1.partial":                                 false,
		"tokenizer-" + digest + ".json":                          false,
		"run-3-point-1-" + digest + ".jsonl.gz.salvage-1":        false,
	} {
		if got := IsPublishedDetailName(name); got != want {
			t.Fatalf("%s: %v want %v", name, got, want)
		}
	}
}
