package benchexec

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gpuworks.ai/gpuworks/internal/benchrun"
)

// TokenizerFiles keeps the tokenizers a server stores for its benchmarks: the
// ones uploaded to it and the ones it pulled back from a node. Each is named
// by its content (tokenizer-<first 16 hex digits of its SHA-256>.json or
// .tiktoken) and referenced as artifact://<name>, so the reference means the
// same file on every member of a control-plane cluster, whatever their data
// directories (ADR 0120 decision 2).
type TokenizerFiles struct {
	// Dir is the server's benchmark artifact directory, absolute.
	Dir string
	// Keep, when set, is told about a tokenizer just stored here, so that
	// the other members of a cluster know this member holds its bytes before
	// the next material pass lists it. A failure is the caller's to report;
	// the file itself is stored either way. Nil on a single server.
	Keep func(ctx context.Context, digest string, raw []byte) error
	// Fetch, when set, reads the bytes of the tokenizer named name from a
	// member that holds them, for a member that has not received them yet
	// (ADR 0120 decision 2.3). It may return the bytes of any digest
	// starting with the name's prefix; Path checks them. Nil on a single
	// server.
	Fetch func(ctx context.Context, name string) ([]byte, error)
}

// tokenizerDigestDigits is how many hex digits of the SHA-256 name a stored
// tokenizer.
const tokenizerDigestDigits = 16

// legacyFetchedPrefix named the copies pulled back from a node before upload
// and fetch shared one name; they are content-named the same way. v26.11 and
// v26.12 servers wrote them into the artifact directory, where they stay
// after an upgrade.
//
// compat: until v26.12 tokenizer-fetched-<digest> files older servers stored
const legacyFetchedPrefix = "tokenizer-fetched-"

// TokenizerName is the name a tokenizer with these bytes is stored under,
// ext being ".json" or ".tiktoken".
func TokenizerName(raw []byte, ext string) string {
	sum := sha256.Sum256(raw)
	return "tokenizer-" + hex.EncodeToString(sum[:])[:tokenizerDigestDigits] + ext
}

// TokenizerDigestPrefix answers the SHA-256 prefix a content-named tokenizer
// file name carries: tokenizer-<16 hex>.ext, or the older
// tokenizer-fetched-<16 hex>.ext. A name without one (an upload before
// content naming) answers false.
func TokenizerDigestPrefix(name string) (string, bool) {
	ext := filepath.Ext(name)
	if ext != ".json" && ext != benchrun.TiktokenExtension {
		return "", false
	}
	stem := strings.TrimSuffix(name, ext)
	digits, ok := strings.CutPrefix(stem, legacyFetchedPrefix)
	if !ok {
		digits, ok = strings.CutPrefix(stem, "tokenizer-")
	}
	if !ok || len(digits) != tokenizerDigestDigits || strings.Trim(digits, "0123456789abcdef") != "" {
		return "", false
	}
	return digits, true
}

// Store writes raw, a tokenizer whose stored extension is ext, under its
// content name and answers the name. A file already there with the same
// bytes is left as it is; one with other bytes (a torn earlier write) is
// replaced whole. Writers go through a temporary file and a rename, so no
// reader sees part of a file.
func (f TokenizerFiles) Store(ctx context.Context, raw []byte, ext string) (string, error) {
	name := TokenizerName(raw, ext)
	if err := f.write(name, raw); err != nil {
		return "", err
	}
	if f.Keep != nil {
		sum := sha256.Sum256(raw)
		if err := f.Keep(ctx, hex.EncodeToString(sum[:]), raw); err != nil {
			return name, &KeepError{Err: err}
		}
	}
	return name, nil
}

// KeepError is a Store whose file is stored but whose holder was not
// recorded for the other members; the next material pass records it.
type KeepError struct{ Err error }

func (e *KeepError) Error() string {
	return "record the stored tokenizer for the cluster: " + e.Err.Error()
}
func (e *KeepError) Unwrap() error { return e.Err }

func (f TokenizerFiles) write(name string, raw []byte) error {
	if f.Dir == "" {
		return errors.New("benchmark artifact directory unavailable")
	}
	target := filepath.Join(f.Dir, name)
	if current, err := os.ReadFile(target); err == nil && bytes.Equal(current, raw) {
		return nil
	}
	if err := os.MkdirAll(f.Dir, 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(f.Dir, ".tokenizer-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o640); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), target)
}

// Path answers the file a server run opens for file, a tokenizer file
// reference (benchrun.TokenizerFileRef). A managed reference resolves by name
// in this server's own directory: artifact://<name>, or an absolute path
// in a directory named benchmark-artifacts that an older upload stored with
// its member's data directory (ADR 0120 decision 2.4). When this member
// does not have the file yet, Fetch brings it from a member that does and
// it is stored here before the run opens it. Any other reference is opened
// as written. A file nobody holds is fs.ErrNotExist naming the reference.
func (f TokenizerFiles) Path(ctx context.Context, file string) (string, error) {
	name, managed := benchrun.ManagedTokenizerName(file)
	if !managed {
		return file, nil
	}
	if f.Dir == "" {
		return "", errors.New("benchmark artifact directory unavailable")
	}
	local := filepath.Join(f.Dir, name)
	if info, err := os.Lstat(local); err == nil && info.Mode().IsRegular() {
		return local, nil
	}
	missing := &fs.PathError{Op: "open", Path: file, Err: fs.ErrNotExist}
	prefix, named := TokenizerDigestPrefix(name)
	if f.Fetch == nil || !named {
		return "", missing
	}
	raw, err := f.Fetch(ctx, name)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("%w: %v", missing, err)
	}
	sum := sha256.Sum256(raw)
	if !strings.HasPrefix(hex.EncodeToString(sum[:]), prefix) {
		return "", fmt.Errorf("%w: the bytes fetched for %s do not match its name", missing, name)
	}
	if err := f.write(name, raw); err != nil {
		return "", err
	}
	return local, nil
}
