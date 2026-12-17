package benchrun

import (
	"net/url"
	"path/filepath"
	"strings"

	"gpuworks.ai/gpuworks/pkg/bench/tokenizer"
)

// ArtifactTokenizerScheme names a tokenizer the server keeps in its benchmark
// artifact directory by file name alone, wherever that directory is.
const ArtifactTokenizerScheme = "artifact://"

// artifactDirectoryName is the last element of every server's benchmark
// artifact directory (<data directory>/benchmark-artifacts).
const artifactDirectoryName = "benchmark-artifacts"

// TokenizerFileRef answers the part of a run's tokenizer reference that names
// a file: the reference itself, or the fallback after EngineTokenizerRef. A
// repository (hf://, ms://), an HTTP(S) URL, the engine alone, or no
// reference names no file. Whatever else the loader would open is a file
// reference, valid or not; ManagedTokenizerRef says whether it is the
// server's.
//
// The create endpoint and the cluster material code share these, so what one
// of them takes for a server file is a server file to the other (ADR 0095,
// addendum of 2026-12-05).
func TokenizerFileRef(ref string) (string, bool) {
	ref = strings.TrimSpace(ref)
	if fallback, engine := tokenizer.IsEngineRef(ref); engine {
		ref = fallback
	}
	if ref == "" || strings.HasPrefix(ref, "hf://") || strings.HasPrefix(ref, "ms://") {
		return "", false
	}
	if u, err := url.Parse(ref); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		return "", false
	}
	return ref, true
}

// ManagedTokenizerRef reports whether a run whose load comes from
// loadOrigin reads file, from TokenizerFileRef, as a tokenizer a server
// keeps. Only a server-origin run reads server files: a node reads its own
// disk whatever the path looks like. The file then has the shape upload and
// node fetch write: artifact://tokenizer-<name>.json or .tiktoken, or a clean absolute
// path whose directory is named benchmark-artifacts and whose file name
// starts with tokenizer-. Which member's directory it is in is not part of
// the shape: a member whose own directory is elsewhere still treats the
// reference as material and reports it as another member's path.
func ManagedTokenizerRef(file, loadOrigin string) bool {
	if !ServerReadsTokenizer(loadOrigin) {
		return false
	}
	if name, ok := ArtifactTokenizerName(file); ok {
		return name != ""
	}
	_, ok := legacyArtifactTokenizerName(file)
	return ok
}

// ArtifactTokenizerName answers the file name an artifact:// reference
// names, "" when that name is not a tokenizer-*.json or tokenizer-*.tiktoken
// file name, and false when file is not an artifact:// reference at all.
func ArtifactTokenizerName(file string) (string, bool) {
	name, ok := strings.CutPrefix(file, ArtifactTokenizerScheme)
	if !ok {
		return "", false
	}
	if !artifactTokenizerFileName(name) {
		return "", true
	}
	return name, true
}

// artifactTokenizerFileName reports whether name is a plain file name a
// server writes a tokenizer under: tokenizer-<anything>.json or .tiktoken.
func artifactTokenizerFileName(name string) bool {
	return filepath.Base(name) == name && !strings.ContainsAny(name, "/\\\x00") && name != "." && name != ".." &&
		strings.HasPrefix(name, "tokenizer-") && (strings.HasSuffix(name, ".json") || strings.HasSuffix(name, TiktokenExtension))
}

// TiktokenExtension is the extension a stored tiktoken vocabulary takes.
const TiktokenExtension = ".tiktoken"

// ArtifactTokenizerRef is the reference upload and node fetch answer for a
// tokenizer stored under name: the same on every member, whatever its data
// directory (ADR 0120 decision 2.1).
func ArtifactTokenizerRef(name string) string { return ArtifactTokenizerScheme + name }

// ManagedTokenizerName answers the file name, in the executing server's own
// benchmark artifact directory, that a managed reference (ManagedTokenizerRef)
// resolves to: the name of an artifact:// reference, or the file name of an
// absolute path in a directory named benchmark-artifacts, which an older
// upload stored with the data directory of the member that took it (ADR 0120
// decision 2.4). The run row keeps the reference as written; only the reader
// resolves it.
func ManagedTokenizerName(file string) (string, bool) {
	if name, ok := ArtifactTokenizerName(file); ok {
		return name, name != ""
	}
	return legacyArtifactTokenizerName(file)
}

// legacyArtifactTokenizerName answers the file name of a clean absolute path
// whose directory is named benchmark-artifacts and whose file name starts
// with tokenizer-: the reference tokenizer upload and node fetch answered
// before they answered artifact:// (ADR 0120 decision 2.4). Run rows those
// servers wrote keep it, and the create endpoint still takes one in its own
// directory (checkBenchmarkTokenizerFile), which goes together with this.
//
// compat: until v26.12 run rows and callers holding an absolute benchmark-artifacts tokenizer path
func legacyArtifactTokenizerName(file string) (string, bool) {
	if !filepath.IsAbs(file) || filepath.Clean(file) != file || filepath.Base(filepath.Dir(file)) != artifactDirectoryName {
		return "", false
	}
	name := filepath.Base(file)
	if !strings.HasPrefix(name, "tokenizer-") {
		return "", false
	}
	return name, true
}

// ServerReadsTokenizer reports whether a run whose load comes from
// loadOrigin reads its tokenizer on the server: "server", or no origin at
// all, which the create endpoint never stores and which is taken the way the
// material code took every row before it looked at the origin.
func ServerReadsTokenizer(loadOrigin string) bool {
	return loadOrigin == "server" || loadOrigin == ""
}
