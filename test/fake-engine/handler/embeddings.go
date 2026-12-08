package handler

import (
	"crypto/sha256"
	"encoding/json"
	"math"
	"net/http"
)

// The fixture uses the first four bytes of a SHA-256 digest as coordinates.
// Identical inputs match across requests. The vectors carry no language semantics.
func fixtureVector(input string) [4]float64 {
	digest := sha256.Sum256([]byte(input))
	var vector [4]float64
	for i := range vector {
		vector[i] = (float64(digest[i]) - 127.5) / 128
	}
	return vector
}

func tokenSequence(items []any) (string, bool) {
	if len(items) == 0 {
		return "", false
	}
	for _, item := range items {
		id, ok := item.(float64)
		if !ok || id < 0 || math.Trunc(id) != id {
			return "", false
		}
	}
	raw, err := json.Marshal(items)
	return string(raw), err == nil
}

type embeddingInput struct {
	text   string
	tokens int
}

func embeddingInputs(input any) ([]embeddingInput, bool) {
	if text, ok := input.(string); ok {
		return []embeddingInput{{text, len(text)}}, text != ""
	}
	items, ok := input.([]any)
	if !ok || len(items) == 0 {
		return nil, false
	}
	if _, numeric := items[0].(float64); numeric {
		tokens, valid := tokenSequence(items)
		return []embeddingInput{{tokens, len(items)}}, valid
	}
	_, textBatch := items[0].(string)
	inputs := make([]embeddingInput, len(items))
	for index, item := range items {
		if textBatch {
			text, ok := item.(string)
			if !ok || text == "" {
				return nil, false
			}
			inputs[index] = embeddingInput{text, len(text)}
		} else {
			tokens, _ := item.([]any)
			encoded, ok := tokenSequence(tokens)
			if !ok {
				return nil, false
			}
			inputs[index] = embeddingInput{encoded, len(tokens)}
		}
	}
	return inputs, true
}

func embeddingsHandler(opts Options) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireMethod(w, r, http.MethodPost) {
			return
		}
		var request struct {
			Input any `json:"input"`
		}
		if err := decodeJSON(r, &request); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		if request.Input == nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "input is required")
			return
		}
		inputs, ok := embeddingInputs(request.Input)
		if !ok {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "expected text or token IDs, individually or in a nonempty batch")
			return
		}
		data := make([]map[string]any, len(inputs))
		tokens := 0
		for i, input := range inputs {
			tokens += input.tokens
			pos := i
			if opts.ReverseEmbeddings {
				pos = len(inputs) - 1 - i
			}
			data[pos] = map[string]any{"object": "embedding", "index": i, "embedding": fixtureVector(input.text)}
		}
		writeJSON(w, map[string]any{"object": "list", "data": data, "model": opts.Model, "usage": map[string]int{"prompt_tokens": tokens, "total_tokens": tokens}})
	}
}
