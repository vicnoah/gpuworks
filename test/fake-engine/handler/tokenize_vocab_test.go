package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type tokenizerCall struct {
	name, method, path, body string
	status                   int
	want                     string
}

func runTokenizerCalls(t *testing.T, opts Options, calls []tokenizerCall) {
	t.Helper()
	server := httptest.NewServer(New(opts))
	defer server.Close()
	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, server.URL+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)
			if body := strings.TrimSuffix(string(raw), "\n"); resp.StatusCode != tc.status || body != tc.want {
				t.Fatalf("= %d %s\nwant %d %s", resp.StatusCode, body, tc.status, tc.want)
			}
		})
	}
}

// Without a vocabulary size the byte tokens are the whole vocabulary; with
// one, the ids past them decode to words up to its end, and past the end to
// nothing with 200, the way vLLM 0.30 and 0.34 answer an id past Qwen3's
// vocabulary.
func TestDetokenizeKnowsTheConfiguredVocabulary(t *testing.T) {
	runTokenizerCalls(t, Options{}, []tokenizerCall{
		{"bytes only by default", "POST", "/detokenize", `{"tokens":[72,300]}`, 200, `{"prompt":"H"}`},
	})
	runTokenizerCalls(t, Options{Vocabulary: 1000, EmptyTokens: []int{500}}, []tokenizerCall{
		{"a byte and a word", "POST", "/detokenize", `{"tokens":[72,300]}`, 200, `{"prompt":"H w300"}`},
		{"the last id", "POST", "/detokenize", `{"tokens":[999]}`, 200, `{"prompt":" w999"}`},
		{"past the end", "POST", "/detokenize", `{"tokens":[1000]}`, 200, `{"prompt":""}`},
		{"far past the end", "POST", "/detokenize", `{"tokens":[5000000]}`, 200, `{"prompt":""}`},
		{"an id that decodes to nothing", "POST", "/detokenize", `{"tokens":[499,500,501]}`, 200, `{"prompt":" w499 w501"}`},
		{"tokenize stays byte-level", "POST", "/tokenize", `{"prompt":"\n"}`, 200, `{"count":1,"max_model_len":40960,"tokens":[10],"token_strs":null}`},
	})
}

// The sglang dialect answers as sglang 0.5.21's serving_tokenize.py does
// (see tokenize_sglang.go).
func TestTokenizeAnswersLikeSGLang(t *testing.T) {
	calls := []tokenizerCall{
		{"model is not checked", "POST", "/v1/tokenize", `{"model":"anything","prompt":"Hi"}`, 200, `{"tokens":[72,105],"count":2,"max_model_len":40960}`},
		{"tokenize at the root", "POST", "/tokenize", `{"prompt":"\n"}`, 200, `{"tokens":[10],"count":1,"max_model_len":40960}`},
		{"detokenize under v1", "POST", "/v1/detokenize", `{"tokens":[72,300]}`, 200, `{"text":"H w300"}`},
		{"detokenize at the root", "POST", "/detokenize", `{"tokens":[105]}`, 200, `{"text":"i"}`},
		{"a fast tokenizer drops an id past the end", "POST", "/v1/detokenize", `{"tokens":[1000,5000000]}`, 200, `{"text":""}`},
		{"no tokens", "POST", "/v1/detokenize", `{"tokens":[]}`, 200, `{"text":""}`},
		{"tokens missing", "POST", "/v1/detokenize", `{}`, 400, `{"object":"error","message":"1 validation error for DetokenizeRequest","type":"Bad Request","param":null,"code":400}`},
		{"prompt missing", "POST", "/v1/tokenize", `{}`, 400, `{"object":"error","message":"1 validation error for TokenizeRequest","type":"Bad Request","param":null,"code":400}`},
		{"GET", "GET", "/v1/detokenize", ``, 405, `{"detail":"Method Not Allowed"}`},
	}
	runTokenizerCalls(t, Options{Dialect: "sglang", Vocabulary: 1000}, calls)
	runTokenizerCalls(t, Options{Dialect: "sglang", Vocabulary: 1000, SlowTokenizer: true}, []tokenizerCall{
		{"a slow tokenizer raises on an id past the end", "POST", "/v1/detokenize", `{"tokens":[72,1000]}`, 500,
			`{"object":"error","message":"Internal server error during detokenization: piece id is out of range.","type":"InternalServerError","param":null,"code":500}`},
		{"and decodes the ids it knows", "POST", "/v1/detokenize", `{"tokens":[72,999]}`, 200, `{"text":"H w999"}`},
	})
}
