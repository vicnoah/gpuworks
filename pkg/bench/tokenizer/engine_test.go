package tokenizer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	fakehandler "gpuworks.ai/gpuworks/test/fake-engine/handler"
)

// recorder counts the requests a target gets and keeps the authorization
// and every path asked.
type recorder struct {
	next     http.Handler
	requests atomic.Int32
	auth     atomic.Value
	paths    sync.Map
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.requests.Add(1)
	r.auth.Store(req.Header.Get("Authorization"))
	r.paths.Store(req.URL.Path, true)
	r.next.ServeHTTP(w, req)
}

// gateway stands in front of an engine as the platform's gateway does
// (inferenceapi's auxiliary routes): it serves tokenize and detokenize only
// under /v1 and forwards them to the engine's root, and answers a deployment
// with tokenize turned off with its 404. The engine behind it is the fake
// engine, so what is decoded is the fixture's, not the gateway's.
type gateway struct {
	engine   http.Handler
	disabled bool
}

func (g gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, ok := strings.CutPrefix(r.URL.Path, "/v1/")
	if !ok || (name != "tokenize" && name != "detokenize") {
		http.Error(w, `{"error":{"message":"not found"}}`, http.StatusNotFound)
		return
	}
	if g.disabled {
		http.Error(w, `{"error":{"message":"deployment m does not expose POST /v1/`+name+`: tokenize is turned off for it"}}`, http.StatusNotFound)
		return
	}
	forwarded := r.Clone(r.Context())
	forwarded.URL.Path = "/" + name
	g.engine.ServeHTTP(w, forwarded)
}

// qwen3Vocabulary is the size of Qwen3's tokenizer vocabulary, the model the
// real engines were checked with.
const qwen3Vocabulary = 151_669

// The target's tokenizer is found where the target serves it: under /v1 on
// the platform's gateway, at the root on a vLLM instance reached directly,
// either on SGLang; detokenize is asked where tokenize answered. The
// vocabulary ends where ids stop decoding: vLLM 0.30 and 0.34 and SGLang over
// a fast tokenizer answer an id past it with 200 and empty text, and SGLang
// over a slow tokenizer refuses it with 500.
func TestEngineVocabularyComesFromTheTargetsOwnDetokenizer(t *testing.T) {
	vllm := fakehandler.New(fakehandler.Options{Model: "m", Vocabulary: qwen3Vocabulary})
	for _, tc := range []struct {
		name           string
		target         http.Handler
		asked, unasked []string
		// short is how far below the vocabulary's end the size found may be.
		short int
	}{
		{"vllm through the gateway", gateway{engine: vllm}, []string{"/v1/tokenize", "/v1/detokenize"}, []string{"/tokenize", "/detokenize"}, 0},
		{"vllm reached directly", vllm, []string{"/v1/tokenize", "/tokenize", "/detokenize"}, []string{"/v1/detokenize"}, 0},
		{"sglang reached directly", fakehandler.New(fakehandler.Options{Dialect: "sglang", Vocabulary: qwen3Vocabulary}), []string{"/v1/tokenize", "/v1/detokenize"}, []string{"/tokenize", "/detokenize"}, 0},
		{"sglang over a slow tokenizer", fakehandler.New(fakehandler.Options{Dialect: "sglang", Vocabulary: qwen3Vocabulary, SlowTokenizer: true}), []string{"/v1/tokenize", "/v1/detokenize"}, []string{"/tokenize", "/detokenize"}, engineProbeWindow - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := &recorder{next: tc.target}
			srv := httptest.NewServer(target)
			defer srv.Close()
			tok, err := LoadEngine(context.Background(), Engine{BaseURL: srv.URL, APIKey: "sk-test", Model: "m"}, 7)
			if err != nil {
				t.Fatal(err)
			}
			if n := target.requests.Load(); n > 48 {
				t.Fatalf("%d requests to build the vocabulary; it should take a few dozen", n)
			}
			if got := target.auth.Load(); got != "Bearer sk-test" {
				t.Fatalf("authorization = %v", got)
			}
			if len(tok.tokens) < engineMinTokens {
				t.Fatalf("only %d tokens sampled", len(tok.tokens))
			}
			for _, entry := range tok.tokens {
				if !isFixtureToken(entry, qwen3Vocabulary) {
					t.Fatalf("entry %q is not a token of the vocabulary", entry)
				}
			}
			draw := rand.New(rand.NewSource(1))
			var want strings.Builder
			for i := 0; i < 50; i++ {
				want.WriteString(tok.tokens[draw.Intn(len(tok.tokens))])
			}
			if text := tok.Sample(rand.New(rand.NewSource(1)), 50); text != want.String() {
				t.Fatalf("sample = %q, want 50 vocabulary tokens joined as they are, %q", text, want.String())
			}
			for _, path := range tc.asked {
				if _, ok := target.paths.Load(path); !ok {
					t.Errorf("%s was not asked", path)
				}
			}
			for _, path := range tc.unasked {
				if _, ok := target.paths.Load(path); ok {
					t.Errorf("%s was asked", path)
				}
			}
			if size := vocabularySizeOf(t, srv.URL); size > qwen3Vocabulary || size < qwen3Vocabulary-tc.short {
				t.Fatalf("vocabulary size = %d, want %d (at most %d short)", size, qwen3Vocabulary, tc.short)
			}
		})
	}
}

// Ids inside the vocabulary may decode to nothing on their own (a
// SentencePiece word-start piece, a special token SGLang skips); one that
// lies where the search looks does not end the vocabulary there.
func TestEngineVocabularyIsNotCutShortByAnIDThatDecodesToNothing(t *testing.T) {
	var empty []int
	for id := 1024; id <= 131072; id *= 2 {
		empty = append(empty, id)
	}
	for _, dialect := range []string{"vllm", "sglang"} {
		t.Run(dialect, func(t *testing.T) {
			srv := httptest.NewServer(fakehandler.New(fakehandler.Options{Model: "m", Dialect: dialect, Vocabulary: qwen3Vocabulary, EmptyTokens: empty}))
			defer srv.Close()
			if size := vocabularySizeOf(t, srv.URL); size != qwen3Vocabulary {
				t.Fatalf("vocabulary size = %d, want %d", size, qwen3Vocabulary)
			}
		})
	}
}

// vocabularySizeOf finds the vocabulary size of the target at base.
func vocabularySizeOf(t *testing.T, base string) int {
	t.Helper()
	e := Engine{HTTP: http.DefaultClient, BaseURL: base, Model: "m"}
	if _, err := e.locate(context.Background()); err != nil {
		t.Fatal(err)
	}
	size, err := e.vocabularySize(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return size
}

// isFixtureToken reports whether entry is the decoding of one id of the fake
// engine's vocabulary of size ids: a byte below 128, or the word of an id
// past the bytes.
func isFixtureToken(entry string, size int) bool {
	if len(entry) == 1 {
		return entry[0] < 0x80
	}
	var id int
	if _, err := fmt.Sscanf(entry, " w%d", &id); err != nil {
		return false
	}
	return entry == fmt.Sprintf(" w%d", id) && id >= 256 && id < size
}

func TestEngineThatDoesNotServeTokenizeSaysSo(t *testing.T) {
	vllm := fakehandler.New(fakehandler.Options{Model: "m", Vocabulary: 1000})
	srv := httptest.NewServer(gateway{engine: vllm, disabled: true})
	defer srv.Close()
	if _, err := LoadEngine(context.Background(), Engine{BaseURL: srv.URL, Model: "m"}, 1); !errors.Is(err, ErrEngineTokenize) || !strings.Contains(err.Error(), "/v1/tokenize answered HTTP 404, /tokenize answered HTTP 404") {
		t.Fatalf("err = %v, want ErrEngineTokenize naming both paths", err)
	}
	// A refusal other than "no such path" is the endpoint's answer: the
	// root is not tried after it.
	refusing := &recorder{next: vllm}
	refused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/tokenize" {
			http.Error(w, `{"error":{"message":"invalid api key"}}`, http.StatusUnauthorized)
			return
		}
		refusing.ServeHTTP(w, r)
	}))
	defer refused.Close()
	if _, err := LoadEngine(context.Background(), Engine{BaseURL: refused.URL, Model: "m"}, 1); !errors.Is(err, ErrEngineTokenize) || !strings.Contains(err.Error(), "/v1/tokenize answered HTTP 401") {
		t.Fatalf("err = %v, want the 401 of /v1/tokenize", err)
	}
	if n := refusing.requests.Load(); n != 0 {
		t.Fatalf("the root was tried after a 401: %d requests", n)
	}
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/tokenize" {
			_, _ = io.WriteString(w, `{"count":1,"max_model_len":4096,"tokens":[198],"token_strs":null}`)
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
	}))
	defer broken.Close()
	if _, err := LoadEngine(context.Background(), Engine{BaseURL: broken.URL, Model: "m"}, 1); err == nil {
		t.Fatal("an engine that cannot decode id 0 gave a vocabulary")
	}
}
