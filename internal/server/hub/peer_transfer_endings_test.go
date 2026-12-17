package hub

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// peerTransferEnding is one place the server ends a peer copy: the file and
// function it is in, and the code expression it records.
type peerTransferEnding struct {
	file, function, code string
}

// peerTransferEndingWriters are the calls that end a peer copy, and the
// index of the argument that carries its transfer_error_code.
var peerTransferEndingWriters = map[string]int{
	"SetModelSyncDownloadRequiredCode": 3,
	"FailImageSyncIfActiveCode":        4,
	"failOwnedImageSync":               4,
	"KeepImageSourceAccount":           4,
	"KeepModelSourceAccount":           3,
}

// peerTransferFailureCode is the classifier whose answer, for an error that
// carries no peer outcome, is the fallback PEER_TRANSFER_FAILED.
const peerTransferFailureCode = "messages.PeerTransferFailureCode"

// Every way the server ends a peer copy records a code (ADR 0067, ADR 0127
// decision 5). The table lists each ending and the code it writes; a new
// ending fails here until it is added with its code. The fallback can only
// come from the sites that end a copy on an error the copy returned.
//
// go test ./internal/server/hub -run '^TestEveryPeerTransferEndingRecordsItsCode$' -count=1
func TestEveryPeerTransferEndingRecordsItsCode(t *testing.T) {
	want := []peerTransferEnding{
		// Model copies (controller).
		{"controller/modelsync.go", "fallbackModelDownload", "messages.ErrorPeerNoSource"},
		{"controller/modelsync.go", "fallbackModelDownload", "messages.ErrorPeerPublicDownloadUnavailable"},
		{"controller/modelsync.go", "syncModelWithin", "messages.ErrorPeerSourceUnavailable"},
		{"controller/modelsync.go", "runModelSync", peerTransferFailureCode + "(err)"},
		{"controller/modelsync_diagnostics.go", "expireModelSyncConfirmation", "messages.ErrorPeerTargetUnconfirmed"},
		{"controller/modelsync_diagnostics.go", "expireModelSyncConfirmation", "messages.ErrorPeerTransferInterrupted"},
		{"controller/modelsync_operator.go", "cancelModelSync", "messages.ErrorPeerTransferCanceled"},
		{"controller/modelsync_operator.go", "cancelModelSync", "messages.ErrorPeerTransferCanceled"},
		{"controller/modelsync_takeover.go", "takeOverPeerCopy", "messages.ErrorPeerTransferInterrupted"},
		// The source's account of a model copy (hub), on the copy's return
		// and in the wait after its cancel: the code the source's refusal
		// carried (messages.PeerSourceRefusalCode), never empty there.
		{"hub/model_source_account.go", "keepModelSourceAccount", "code"},
		// Image copies (hub).
		{"hub/image_sync.go", "awaitImageConfirmation", "messages.ErrorPeerTargetUnconfirmed"},
		{"hub/image_sync.go", "failOwnedImageSync", "code"},
		{"hub/image_sync.go", "keepImageSourceAccount", "code"},
		{"hub/image_sync.go", "finishDirectImageSync", "messages.ErrorPeerArchiveTooLarge"},
		{"hub/image_sync.go", "finishDirectImageSync", "messages.ErrorPeerTargetBusy"},
		{"hub/image_sync.go", "runDirectImageSync", "messages.ErrorPeerSourceUnavailable"},
		{"hub/image_sync.go", "runDirectImageSync", "messages.ErrorPeerSourceUnavailable"},
		{"hub/image_sync.go", "runDirectImageSync", "offline.Code()"},
		{"hub/image_sync.go", "runDirectImageSync", peerTransferFailureCode + "(err)"},
		{"hub/image_sync.go", "runDirectImageSync", peerTransferFailureCode + "(err)"},
		{"hub/image_sync.go", "startImageSync", "code"},
		{"hub/image_sync.go", "startImageSync", "messages.ErrorPeerSourceUnavailable"},
		{"hub/image_sync.go", "trackImageTransfer", peerTransferFailureCode + "(copyErr)"},
		{"hub/image_takeover.go", "check", "code"},
		{"hub/image_takeover.go", "check", "messages.ErrorPeerTakeoverFailed"},
		{"hub/image_takeover.go", "awaitAdoptedImageReceiver", "messages.ErrorPeerTransferInterrupted"},
	}
	got := peerTransferEndings(t, "..")
	if strings.Join(endingLines(got), "\n") != strings.Join(endingLines(want), "\n") {
		t.Fatalf("peer copy endings and their codes changed:\ngot:\n%s\nwant:\n%s", strings.Join(endingLines(got), "\n"), strings.Join(endingLines(want), "\n"))
	}
	// The sites that end a copy on the error it returned: a source session
	// that ended, a dial that failed, a source or target gone between
	// relay-busy retries carry their own code there; anything else is
	// PEER_TRANSFER_FAILED.
	remainder := map[string]bool{
		"controller/modelsync.go runModelSync": true,
		"hub/image_sync.go runDirectImageSync": true,
		"hub/image_sync.go trackImageTransfer": true,
	}
	for _, ending := range got {
		if ending.code == `""` {
			t.Errorf("%s %s ends a peer copy without a code", ending.file, ending.function)
		}
		if strings.HasPrefix(ending.code, peerTransferFailureCode+"(") && !remainder[ending.file+" "+ending.function] {
			t.Errorf("%s %s can record the fallback PEER_TRANSFER_FAILED for an ending it knows", ending.file, ending.function)
		}
	}
}

func endingLines(endings []peerTransferEnding) []string {
	lines := make([]string, 0, len(endings))
	for _, ending := range endings {
		lines = append(lines, ending.file+" "+ending.function+" "+ending.code)
	}
	sort.Strings(lines)
	return lines
}

// peerTransferEndings parses every non-test Go file under root (the server
// tree) and returns the calls that end a peer copy.
func peerTransferEndings(t *testing.T, root string) []peerTransferEnding {
	t.Helper()
	var out []peerTransferEnding
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				index, ok := peerTransferEndingWriters[sel.Sel.Name]
				if !ok {
					return true
				}
				if index >= len(call.Args) {
					t.Errorf("%s: %s has %d arguments", fset.Position(call.Pos()), sel.Sel.Name, len(call.Args))
					return true
				}
				var code bytes.Buffer
				if err := printer.Fprint(&code, fset, call.Args[index]); err != nil {
					t.Fatal(err)
				}
				out = append(out, peerTransferEnding{file: filepath.ToSlash(rel), function: fn.Name.Name, code: code.String()})
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
