package proto

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"
)

// Every code declared with the peer target codes is one the target can give
// (IsPeerTargetErrorCode), and all but the fallback name a cause
// (PeerTargetCauseCodes), so a code added to the declarations without the
// list fails here; IMAGE_ARCHIVE_LOAD_FAILED, declared with the RPC codes,
// is a cause code too (GWKS-1048).
//
// go test ./internal/proto -run '^TestEveryPeerTargetCodeIsInTheCauseList$' -count=1
func TestEveryPeerTargetCodeIsInTheCauseList(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "peer_transfer_target.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	declared := []string{ErrorArchiveLoad}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			for _, value := range spec.(*ast.ValueSpec).Values {
				lit, ok := value.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Fatalf("peer target code %s is not a string literal", value)
				}
				code, _ := strconv.Unquote(lit.Value)
				declared = append(declared, code)
			}
		}
	}
	causes := PeerTargetCauseCodes()
	for _, code := range declared {
		if !IsPeerTargetErrorCode(code) {
			t.Errorf("%s is declared as a peer target code but IsPeerTargetErrorCode rejects it", code)
		}
		if cause := slices.Contains(causes, code); cause == (code == ErrorPeerTransferFailed) {
			t.Errorf("%s: in PeerTargetCauseCodes = %v, want every code but the fallback", code, cause)
		}
	}
	if len(causes) != len(declared)-1 {
		t.Errorf("PeerTargetCauseCodes = %v, want the %d declared codes but the fallback", causes, len(declared)-1)
	}
	if IsPeerTargetErrorCode("PEER_SOURCE_DISCONNECTED") || IsPeerTargetErrorCode("") {
		t.Error("IsPeerTargetErrorCode accepts a code the target does not give")
	}
}
