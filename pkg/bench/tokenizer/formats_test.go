package tokenizer

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"testing"
)

// A tiktoken vocabulary as Kimi ships it: "<base64 bytes> <rank>" per line,
// including byte-level entries that are not whole UTF-8 text on their own.
func tiktokenFixture() string {
	var b strings.Builder
	entries := []string{"Hello", " world", "\n", "的", " token", "\xe4\xbd"} // the last ends inside a character
	for i, e := range entries {
		fmt.Fprintf(&b, "%s %d\n", base64.StdEncoding.EncodeToString([]byte(e)), i)
	}
	return b.String()
}

func TestTiktokenVocabularySamplesWholeTextOnly(t *testing.T) {
	tok, err := LoadTiktoken(strings.NewReader(tiktokenFixture()))
	if err != nil {
		t.Fatal(err)
	}
	if len(tok.tokens) != 5 {
		t.Fatalf("tokens = %q, want the five whole-text entries", tok.tokens)
	}
	text := tok.Sample(rand.New(rand.NewSource(1)), 200)
	if strings.ContainsRune(text, '�') || !strings.Contains(text, "Hello") {
		t.Fatalf("sample = %q", text)
	}
	for _, bad := range []string{"", "not-base64! 1\n", "SGVsbG8= x\n", "SGVsbG8=\n"} {
		if _, err := LoadTiktoken(strings.NewReader(bad)); err == nil {
			t.Errorf("LoadTiktoken(%q) accepted", bad)
		}
	}
}

func TestLoadFileTellsTokenizerJSONFromTiktoken(t *testing.T) {
	if tok, err := LoadFile(strings.NewReader("\n  " + validTokenizer)); err != nil || tok.decoded {
		t.Fatalf("tokenizer.json: %v decoded=%v", err, tok != nil && tok.decoded)
	}
	if tok, err := LoadFile(strings.NewReader(tiktokenFixture())); err != nil || !tok.decoded {
		t.Fatalf("tiktoken: %v", err)
	}
	if _, err := LoadFile(strings.NewReader("   ")); err == nil {
		t.Fatal("an empty file loaded")
	}
}

// A repository without tokenizer.json (404) is asked for its tiktoken
// vocabulary; any other failure of tokenizer.json is not covered up.
func TestRepositoryRefFallsBackToTiktokenOnlyWhenTokenizerJSONIsMissing(t *testing.T) {
	var asked []string
	tokenizerClient(t, func(r *http.Request) (*http.Response, error) {
		asked = append(asked, r.URL.Path)
		switch {
		case strings.HasSuffix(r.URL.Path, "/tokenizer.json") && strings.Contains(r.URL.Path, "/kimi/"):
			return &http.Response{StatusCode: 404, Status: "404 Not Found", Body: io.NopCloser(strings.NewReader("Entry not found")), Header: make(http.Header)}, nil
		case strings.HasSuffix(r.URL.Path, "/tiktoken.model"):
			return tokenizerResponse(tiktokenFixture()), nil
		default:
			return &http.Response{StatusCode: 403, Status: "403 Forbidden", Body: io.NopCloser(strings.NewReader("gated")), Header: make(http.Header)}, nil
		}
	})
	tok, err := LoadRef(context.Background(), "hf://moonshotai/kimi/@abc")
	if err != nil || !tok.decoded {
		t.Fatalf("tiktoken repository: tok=%v err=%v asked=%v", tok, err, asked)
	}
	asked = nil
	if _, err := LoadRef(context.Background(), "hf://org/gated"); err == nil || !errors.Is(err, ErrDownload) {
		t.Fatalf("gated repository err = %v", err)
	}
	for _, path := range asked {
		if strings.HasSuffix(path, "/tiktoken.model") {
			t.Fatalf("a 403 on tokenizer.json fell back to %s", path)
		}
	}
}
