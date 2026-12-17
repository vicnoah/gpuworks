package handler

import (
	"encoding/json"
	"net/http"
	"strings"
)

// The sglang dialect's tokenizer endpoints answer the way sglang 0.5.21's do
// (python/sglang/srt/entrypoints/http_server.py and
// entrypoints/openai/serving_tokenize.py): POST at the root and under /v1
// alike; tokenize takes a prompt and answers {"tokens","count",
// "max_model_len"}; detokenize answers {"text"}. Neither checks the model
// name. Detokenize is the tokenizer's decode with no check of the ids, so an
// id the vocabulary lacks is dropped by a fast tokenizer and the answer is
// still 200; over a slow (SentencePiece) tokenizer decode raises "piece id is
// out of range." and, since that message does not mention decoding, SGLang
// answers 500. Errors are SGLang's ErrorResponse, not nested under "error",
// and a body that fails validation is its 400 "Bad Request" (the message,
// pydantic's whole error text there, is shortened here). Chat messages, lists
// of prompts and lists of token lists are not served by the fixture.

func registerSGLangTokenize(mux *http.ServeMux, opts Options) {
	tokenize := func(w http.ResponseWriter, r *http.Request) {
		if !requirePOSTLikeFastAPI(w, r) {
			return
		}
		var request struct {
			Prompt *string `json:"prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Prompt == nil {
			writeSGLangError(w, http.StatusBadRequest, "Bad Request", "1 validation error for TokenizeRequest")
			return
		}
		ids := tokenizeText(*request.Prompt, false).Tokens
		writeRawJSON(w, struct {
			Tokens      []int `json:"tokens"`
			Count       int   `json:"count"`
			MaxModelLen int   `json:"max_model_len"`
		}{ids, len(ids), defaultMaxModelLen})
	}
	detokenize := func(w http.ResponseWriter, r *http.Request) {
		if !requirePOSTLikeFastAPI(w, r) {
			return
		}
		var request struct {
			Tokens *[]int `json:"tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Tokens == nil {
			writeSGLangError(w, http.StatusBadRequest, "Bad Request", "1 validation error for DetokenizeRequest")
			return
		}
		var text strings.Builder
		for _, id := range *request.Tokens {
			piece, known := opts.decode(id)
			if !known && opts.SlowTokenizer {
				writeSGLangError(w, http.StatusInternalServerError, "InternalServerError", "Internal server error during detokenization: piece id is out of range.")
				return
			}
			text.WriteString(piece)
		}
		writeRawJSON(w, struct {
			Text string `json:"text"`
		}{text.String()})
	}
	for _, prefix := range []string{"", "/v1"} {
		mux.HandleFunc(prefix+"/tokenize", tokenize)
		mux.HandleFunc(prefix+"/detokenize", detokenize)
	}
}

// writeSGLangError is SGLang's ErrorResponse body.
func writeSGLangError(w http.ResponseWriter, status int, errorType, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Object  string  `json:"object"`
		Message string  `json:"message"`
		Type    string  `json:"type"`
		Param   *string `json:"param"`
		Code    int     `json:"code"`
	}{"error", message, errorType, nil, status})
}
