package app

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"sort"
	"strings"
	"testing"
)

// peerReceiveSite is one place the target of a peer copy says the copy
// failed: a failure status report, or a refusal its listen answers with. code
// is the expression that carries the code.
type peerReceiveSite struct {
	file, function, kind, code string
}

// peerReceiveFunctions are the functions a peer copy's target runs: the
// listens that answer the server, and what reports the copy's outcome.
var peerReceiveFunctions = map[string]map[string]bool{
	"model_sync.go":   {"rpcModelSyncListen": true, "waitModelSync": true},
	"image_sync.go":   {"rpcImageSyncListen": true, "waitImageSync": true},
	"image_stream.go": {"streamImage": true},
}

// peerListenFunctions answer the server's listen call: each error they
// return is a refusal the server records on the copy's row.
var peerListenFunctions = map[string]bool{"rpcModelSyncListen": true, "rpcImageSyncListen": true}

// Every failure the target of a peer copy reports, and every refusal its
// listen answers with, carries a code (ADR 0067 decision 1, ADR 0127
// decision 5): the server records it on the copy's row, and the console
// reads the row by its code. The table lists each site and its code; a new
// site fails here until it is added with one.
//
// go test ./internal/agent/app -run '^TestEveryPeerReceiveFailureCarriesACode$' -count=1
func TestEveryPeerReceiveFailureCarriesACode(t *testing.T) {
	want := []peerReceiveSite{
		// Model copies.
		{"model_sync.go", "rpcModelSyncListen", "refusal", "peerRefusal(proto.ErrorPeerTransferFailed, err)"},
		{"model_sync.go", "rpcModelSyncListen", "refusal", "peerRefusal(proto.ErrorPeerTransferFailed, err)"},
		{"model_sync.go", "rpcModelSyncListen", "refusal", "peerRefusal(proto.ErrorPeerTransferFailed, err)"},
		{"model_sync.go", "rpcModelSyncListen", "refusal", "peerRefusal(proto.ErrorPeerTransferFailed, errors.New(\"model sync listen requires transfer_id, key, target_path, and token\"))"},
		{"model_sync.go", "rpcModelSyncListen", "refusal", "peerRefusal(proto.ErrorPeerArchiveTooLarge, fmt.Errorf(\"model sync of %d bytes exceeds the %d-byte transfer limit\", p.ExpectedFileBytes, modelArchiveHardLimit))"},
		{"model_sync.go", "rpcModelSyncListen", "refusal", "peerRefusal(proto.ErrorPeerTargetStorageUnavailable, err)"},
		{"model_sync.go", "rpcModelSyncListen", "refusal", "peerRefusal(proto.ErrorPeerTargetStorageUnavailable, errors.New(\"the target storage is not ready on this node\"))"},
		{"model_sync.go", "rpcModelSyncListen", "refusal", "peerRefusal(proto.ErrorPeerTargetStorageUnavailable, errors.New(\"the target storage is not mounted on this node any more\"))"},
		{"model_sync.go", "rpcModelSyncListen", "refusal", "peerRefusal(proto.ErrorPeerTransferFailed, err)"},
		{"model_sync.go", "rpcModelSyncListen", "refusal", "remountRefusal(err)"},
		{"model_sync.go", "rpcModelSyncListen", "refusal", "peerRefusal(spaceRefusalCode(err), err)"},
		{"model_sync.go", "rpcModelSyncListen", "refusal", "peerRefusal(proto.ErrorPeerTransferFailed, err)"},
		{"model_sync.go", "rpcModelSyncListen", "report", "proto.ErrorPeerTransferFailed"},
		{"model_sync.go", "waitModelSync", "report", "modelReceiveFailureCode(err)"},
		{"model_sync.go", "waitModelSync", "report", "proto.ErrorPeerCopyInvalid"},
		// Image copies.
		{"image_sync.go", "rpcImageSyncListen", "refusal", "peerRefusal(proto.ErrorPeerTransferFailed, err)"},
		{"image_sync.go", "rpcImageSyncListen", "refusal", "peerRefusal(proto.ErrorPeerTransferFailed, err)"},
		{"image_sync.go", "rpcImageSyncListen", "refusal", "peerRefusal(proto.ErrorPeerTransferFailed, err)"},
		{"image_sync.go", "rpcImageSyncListen", "refusal", "peerRefusal(proto.ErrorPeerTransferFailed, errors.New(\"image sync listen requires transfer_id, image_ref, and token\"))"},
		{"image_sync.go", "rpcImageSyncListen", "refusal", "peerRefusal(proto.ErrorPeerArchiveTooLarge, fmt.Errorf(\"image archive exceeds %d-byte limit\", imageArchiveMaxBytes))"},
		{"image_sync.go", "rpcImageSyncListen", "refusal", "peerRefusal(proto.ErrorPeerTargetUnsupported, fmt.Errorf(\"runtime %s does not support direct image save/load\", i.driverName()))"},
		{"image_sync.go", "rpcImageSyncListen", "refusal", "peerRefusal(spaceRefusalCode(err), fmt.Errorf(\"target disk precheck failed: %w\", err))"},
		{"image_sync.go", "waitImageSync", "report", "imageReceiveFailureCode(err)"},
		{"image_stream.go", "streamImage", "report", "imageLoadFailureCode(err, archive.failed())"},
	}
	got := peerReceiveSites(t)
	if strings.Join(siteLines(got), "\n") != strings.Join(siteLines(want), "\n") {
		t.Fatalf("peer receive failures and their codes changed:\ngot:\n%s\nwant:\n%s", strings.Join(siteLines(got), "\n"), strings.Join(siteLines(want), "\n"))
	}
	for _, site := range got {
		if site.code == "" || site.code == `""` {
			t.Errorf("%s %s has a %s without a code", site.file, site.function, site.kind)
		}
		// A refusal is built where its code is chosen: peerRefusal names
		// it; remountRefusal keeps the storage gate's STORAGE_REMOUNTING.
		if site.kind == "refusal" && !strings.HasPrefix(site.code, "peerRefusal(") && !strings.HasPrefix(site.code, "remountRefusal(") {
			t.Errorf("%s %s refuses with %s, which carries no code", site.file, site.function, site.code)
		}
	}
}

func siteLines(sites []peerReceiveSite) []string {
	lines := make([]string, 0, len(sites))
	for _, site := range sites {
		lines = append(lines, site.file+" "+site.function+" "+site.kind+" "+site.code)
	}
	sort.Strings(lines)
	return lines
}

// peerReceiveSites parses the target's peer copy files and returns, in the
// functions a target runs, each failure report (a proto.ModelFileStatus in
// state MFFailed, a proto.ImageNodeStatus in state "failed") with its
// TransferErrorCode, and, in the listens, each error returned with its
// expression. A report without TransferErrorCode is listed with an empty
// code.
func peerReceiveSites(t *testing.T) []peerReceiveSite {
	t.Helper()
	fset := token.NewFileSet()
	render := func(n ast.Node) string {
		var b bytes.Buffer
		if err := printer.Fprint(&b, fset, n); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	var out []peerReceiveSite
	for name, functions := range peerReceiveFunctions {
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !functions[fn.Name.Name] {
				continue
			}
			seen[fn.Name.Name] = true
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.FuncLit:
					// A callback (Receive, Progress) runs elsewhere; what
					// it returns is not the listen's answer, and a report
					// it sends is not a failure.
					return false
				case *ast.CompositeLit:
					typ := render(node.Type)
					if typ != "proto.ModelFileStatus" && typ != "proto.ImageNodeStatus" {
						return true
					}
					fields := map[string]string{}
					for _, elt := range node.Elts {
						if kv, ok := elt.(*ast.KeyValueExpr); ok {
							fields[render(kv.Key)] = render(kv.Value)
						}
					}
					if fields["State"] == "proto.MFFailed" || fields["State"] == `"failed"` {
						out = append(out, peerReceiveSite{file: name, function: fn.Name.Name, kind: "report", code: fields["TransferErrorCode"]})
					}
				case *ast.ReturnStmt:
					if !peerListenFunctions[fn.Name.Name] || len(node.Results) == 0 {
						return true
					}
					last := render(node.Results[len(node.Results)-1])
					if last != "nil" {
						out = append(out, peerReceiveSite{file: name, function: fn.Name.Name, kind: "refusal", code: last})
					}
				}
				return true
			})
		}
		for function := range functions {
			if !seen[function] {
				t.Errorf("%s: %s not found; update peerReceiveFunctions", name, function)
			}
		}
	}
	return out
}
