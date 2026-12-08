package handler

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
)

// A synthetic score for a query/document pair, independent of its position in the request.
func fixtureRerankScore(query string, document any) float64 {
	// Both values came from the JSON decoder.
	pair, _ := json.Marshal([2]any{query, document})
	digest := sha256.Sum256(pair)
	return float64(binary.BigEndian.Uint16(digest[:2])) / 65535
}

func rerankHandler(opts Options) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireMethod(w, r, http.MethodPost) {
			return
		}
		var request struct {
			Query           string `json:"query"`
			Documents       []any  `json:"documents"`
			TopN            *int   `json:"top_n"`
			ReturnDocuments *bool  `json:"return_documents"`
		}
		if err := decodeJSON(r, &request); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		if strings.TrimSpace(request.Query) == "" || len(request.Documents) == 0 {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "query and documents are required")
			return
		}
		sglang := opts.Dialect == "sglang"
		count := len(request.Documents)
		if n := request.TopN; n != nil {
			if *n < 0 || (sglang && *n == 0) {
				writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid top_n")
				return
			}
			if *n > 0 && *n < count {
				count = *n
			}
		}
		type candidate struct {
			index    int
			score    float64
			document any
		}
		ranked := make([]candidate, len(request.Documents))
		tokens := 0
		for index, document := range request.Documents {
			// The fixture tokenizer counts one token per byte of text.
			doc := map[string]any{"text": nil, "multi_modal": nil}
			tokens += len(request.Query)
			switch input := document.(type) {
			case string:
				doc["text"] = input
				tokens += len(input)
			case map[string]any:
				content, ok := input["content"].([]any)
				if !ok {
					writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "document content must be an array")
					return
				}
				doc["multi_modal"] = content
				for _, part := range content {
					item, _ := part.(map[string]any)
					text, _ := item["text"].(string)
					tokens += len(text)
				}
			default:
				writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "expected text or a content object")
				return
			}
			score := fixtureRerankScore(request.Query, document)
			if !sglang {
				document = doc
			} else if request.ReturnDocuments != nil && !*request.ReturnDocuments {
				document = nil
			}
			ranked[index] = candidate{index, score, document}
		}
		sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
		results := make([]map[string]any, count)
		for i, row := range ranked[:count] {
			if sglang {
				results[i] = map[string]any{"index": row.index, "score": row.score, "document": row.document, "meta_info": nil}
			} else {
				results[i] = map[string]any{"index": row.index, "relevance_score": row.score, "document": row.document}
			}
		}
		if sglang {
			writeJSON(w, results)
			return
		}
		writeJSON(w, map[string]any{"id": "fake-engine-rerank", "model": opts.Model, "results": results,
			"usage": map[string]int{"prompt_tokens": tokens, "total_tokens": tokens}})
	}
}
