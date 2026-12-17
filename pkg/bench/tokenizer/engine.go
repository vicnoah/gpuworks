package tokenizer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"unicode/utf8"
)

// EngineRef is the tokenizer reference that names the target's own
// tokenizer, reached through its tokenize and detokenize endpoints
// (enginePrefixes says where they are looked for). What
// follows the prefix, when anything does, is the reference to load instead
// when the endpoint does not answer them.
const EngineRef = "engine:"

// IsEngineRef reports whether ref names the target's tokenizer, and returns
// the fallback reference after it ("" for none).
func IsEngineRef(ref string) (fallback string, ok bool) {
	if !strings.HasPrefix(ref, EngineRef) {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(ref, EngineRef)), true
}

// ErrEngineTokenize is an endpoint that does not serve tokenization: it is
// not vLLM or SGLang, or a platform deployment with tokenize turned off.
var ErrEngineTokenize = errors.New("the endpoint serves neither /v1/tokenize nor /tokenize")

// enginePrefixes are where the tokenize and detokenize endpoints are looked
// for under the base URL, in order: under /v1, where the platform's gateway
// serves them (and SGLang too), then at the root, the only place vLLM serves
// them (an instance reached directly, or an external vLLM endpoint).
var enginePrefixes = []string{"/v1", ""}

// Engine is how the target's tokenizer is reached.
type Engine struct {
	HTTP            *http.Client
	BaseURL, APIKey string
	Model           string
	// prefix is where the endpoints were found (one of enginePrefixes);
	// LoadEngine sets it with the first answer.
	prefix string
}

const (
	// engineSampleTokens is how many vocabulary entries are drawn: enough
	// that a sampled prompt reads like the vocabulary, few enough for a
	// handful of requests.
	engineSampleTokens = 8192
	engineBatch        = 1024
	// engineMaxVocab bounds the vocabulary-size search; the largest
	// vocabularies in use are a few hundred thousand entries.
	engineMaxVocab = 1 << 22
	// engineMinTokens is the fewest whole-text entries a usable sample has.
	engineMinTokens = 256
	// engineProbeWindow is how many consecutive ids each step of the
	// vocabulary-size search decodes at once (vocabularySize).
	engineProbeWindow = 16
)

// LoadEngine builds the sampling vocabulary from the target's own
// detokenizer, so prompts are made of the tokens the engine counts with,
// whatever format its tokenizer ships in (tokenizer.json, tiktoken,
// SentencePiece). It finds the vocabulary size, draws entries at random and
// detokenizes them in batches separated by the newline token: about thirty
// requests, all before any measured request.
func LoadEngine(ctx context.Context, e Engine, seed int64) (*Tokenizer, error) {
	if e.HTTP == nil {
		e.HTTP = http.DefaultClient
	}
	newline, err := e.locate(ctx)
	if err != nil {
		return nil, err
	}
	if len(newline) != 1 {
		return nil, fmt.Errorf("the endpoint tokenizes a newline as %d tokens; cannot separate sampled tokens", len(newline))
	}
	size, err := e.vocabularySize(ctx)
	if err != nil {
		return nil, err
	}
	r := rand.New(rand.NewSource(seed))
	vocab := map[string]int{}
	for drawn := 0; drawn < engineSampleTokens; drawn += engineBatch {
		ids := make([]int, 0, 2*engineBatch)
		for i := 0; i < engineBatch; i++ {
			ids = append(ids, r.Intn(size), newline[0])
		}
		text, err := e.detokenize(ctx, ids)
		if err != nil {
			return nil, err
		}
		pieces := strings.Split(text, "\n")
		// A drawn token that itself holds a newline shifts the pieces; the
		// pieces are still whole decoded text, which is all sampling needs.
		for i, piece := range pieces {
			if piece != "" && utf8.ValidString(piece) && !strings.ContainsRune(piece, utf8.RuneError) {
				vocab[piece] = drawn + i
			}
		}
	}
	tok, err := fromDecodedVocab(vocab)
	if err != nil || len(tok.tokens) < engineMinTokens {
		return nil, fmt.Errorf("the endpoint's detokenizer gave too few usable tokens to sample from")
	}
	return tok, nil
}

// vocabularySize finds where the vocabulary ends, by doubling and then
// bisecting over inVocabulary: the first id from which no id decodes.
func (e Engine) vocabularySize(ctx context.Context) (int, error) {
	// Id 0 is in every vocabulary: an engine that cannot decode it answers
	// nothing the search could read. It may decode to nothing (a special
	// token), so only the error counts.
	if _, err := e.detokenize(ctx, []int{0}); err != nil {
		return 0, err
	}
	known, past := 0, 1024 // in the vocabulary, and from where none is
	for {
		in, err := e.inVocabulary(ctx, past)
		if err != nil {
			return 0, err
		}
		if !in {
			break
		}
		known = past
		if past >= engineMaxVocab {
			return 0, fmt.Errorf("token ids beyond %d still decode to text; cannot find the endpoint's vocabulary size", engineMaxVocab)
		}
		past *= 2
	}
	for past-known > 1 {
		mid := known + (past-known)/2
		in, err := e.inVocabulary(ctx, mid)
		if err != nil {
			return 0, err
		}
		if in {
			known = mid
		} else {
			past = mid
		}
	}
	return past, nil
}

// inVocabulary reports whether the vocabulary reaches id, by decoding the
// engineProbeWindow ids from id on in one request. Past the vocabulary an id
// decodes to nothing: vLLM and SGLang do not check ids against the
// vocabulary, and a fast tokenizer drops one it does not know, answering 200
// with empty text; a tokenizer that raises on it instead (a slow
// SentencePiece one in SGLang) has the request refused (errTokenRefused).
// Inside the vocabulary a single id may decode to nothing as well (a
// SentencePiece word-start piece, a special token SGLang skips), so the
// question is asked of a window: some id of it decoding to text means the
// vocabulary reaches id. A window that straddles the end of a refusing
// tokenizer's vocabulary is refused, so there the size found falls short by
// fewer than engineProbeWindow ids, which sampling does without. The window
// assumes no run of engineProbeWindow or more ids decoding to nothing lies
// where the search looks. SGLang skips special tokens, so a block of them
// decodes to nothing: at the end of the vocabulary (Llama 3's last 256 ids)
// the size found stops where the block starts, leaving out ids sampling
// would not want; a block inside the vocabulary that the search lands on
// cuts the size short there too, and the sample is drawn from fewer ids,
// without an error.
func (e Engine) inVocabulary(ctx context.Context, id int) (bool, error) {
	ids := make([]int, engineProbeWindow)
	for i := range ids {
		ids[i] = id + i
	}
	text, err := e.detokenize(ctx, ids)
	if errors.Is(err, errTokenRefused) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return text != "", nil
}

// errTokenRefused is a detokenize request refused for its token ids: an id
// past the vocabulary of a tokenizer that raises on one.
var errTokenRefused = errors.New("token id refused")

// locate finds where the endpoint serves tokenize by tokenizing a newline
// under each of enginePrefixes, keeps the first that answers in e.prefix,
// and returns the newline's tokens. A path the endpoint does not have
// answers 404 or 405 and the next is tried; any other refusal is the
// endpoint's answer and ends the search.
func (e *Engine) locate(ctx context.Context) ([]int, error) {
	var tried []string
	for _, prefix := range enginePrefixes {
		var out struct {
			Tokens []int `json:"tokens"`
		}
		path := prefix + "/tokenize"
		status, err := e.post(ctx, path, map[string]any{"model": e.Model, "prompt": "\n", "add_special_tokens": false}, &out)
		if err != nil {
			return nil, err
		}
		switch status {
		case http.StatusOK:
			e.prefix = prefix
			return out.Tokens, nil
		case http.StatusNotFound, http.StatusMethodNotAllowed:
			tried = append(tried, fmt.Sprintf("%s answered HTTP %d", path, status))
		default:
			return nil, fmt.Errorf("%w: %s answered HTTP %d", ErrEngineTokenize, path, status)
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrEngineTokenize, strings.Join(tried, ", "))
}

// detokenize decodes ids. vLLM answers {"prompt": text}; SGLang {"text": text}.
// An id past the vocabulary decodes to nothing in both (inVocabulary).
func (e Engine) detokenize(ctx context.Context, ids []int) (string, error) {
	var out struct {
		Prompt *string `json:"prompt"`
		Text   *string `json:"text"`
	}
	path := e.prefix + "/detokenize"
	status, err := e.post(ctx, path, map[string]any{"model": e.Model, "tokens": ids}, &out)
	if err != nil {
		return "", err
	}
	switch {
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return "", fmt.Errorf("%w: %s answered HTTP %d", ErrEngineTokenize, path, status)
	case status >= 400 && status < 500, status == http.StatusInternalServerError:
		// A tokenizer that raises on an id past its vocabulary has the
		// request refused: SGLang over a slow (SentencePiece) tokenizer
		// answers 500 ("piece id is out of range."), and a decode error it
		// recognizes as one 400. Id 0 must decode, so an engine that answers
		// 500 to everything fails the first probe instead of shrinking the
		// vocabulary.
		return "", errTokenRefused
	case status != http.StatusOK:
		return "", fmt.Errorf("%s answered HTTP %d", path, status)
	case out.Prompt != nil:
		return *out.Prompt, nil
	case out.Text != nil:
		return *out.Text, nil
	}
	return "", fmt.Errorf("%s answered without text", path)
}

// post sends body and decodes a 200 answer into out, returning the status.
func (e Engine) post(ctx context.Context, path string, body any, out any) (int, error) {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(e.BaseURL, "/")+path, bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.APIKey)
	}
	resp, err := e.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return 0, err
	}
	if resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(data, out); err != nil {
			return 0, fmt.Errorf("%s answered unreadable JSON: %w", path, err)
		}
	}
	return resp.StatusCode, nil
}
