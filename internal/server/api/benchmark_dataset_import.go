package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"

	"gpuworks.ai/gpuworks/pkg/bench/dataset"
)

// benchmarkDatasetImportLimit bounds the JSONL a dataset import reads.
const benchmarkDatasetImportLimit = 5 << 20

// benchmarkCreateBodyLimit bounds a benchmark create. The create carries the
// dataset an import answered (the console sends it back whole); the import
// measures its own answer against benchmarkDatasetAnswerLimit, below this,
// so a dataset that imports is one a create takes
// (TestABenchmarkDatasetThatImportsAlsoCreates).
const benchmarkCreateBodyLimit = 3 * benchmarkDatasetImportLimit

// benchmarkDatasetAnswerLimit is the most an import answers: a create's
// limit less room for the create's other fields (its name, target and
// search, a few KiB), so a dataset that imports is one a create takes. The
// import measures its own encoded answer against it: a sample is answered
// as a messages document, which grows a prompt line about four times and a
// short plain-text line far more, so no input size bounds the answer.
const benchmarkDatasetAnswerLimit = benchmarkCreateBodyLimit - 256<<10

func (a *apiHandlers) importBenchmarkDataset(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, benchmarkDatasetImportLimit)
	samples, err := dataset.ImportJSONL(r.Body)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	if len(samples) == 0 {
		writeProductError(w, 400, ErrorBenchmarkDatasetEmpty, "dataset contains no samples", nil)
		return
	}
	for i := range samples {
		if samples[i].OutputTokens <= 0 {
			samples[i].OutputTokens = dataset.DefaultImportedOutputTokens
		}
	}
	profile := dataset.ProfileSamples(samples)
	// Encoded as the browser sends it back (JSON.stringify of the parsed
	// answer): < > & as written, not as \u003c and friends. U+2028, U+2029
	// and invalid UTF-8 stay escaped, six bytes where the browser writes
	// three or fewer, so the measure stays an upper bound.
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(dataset.Config{Kind: "imported", Samples: samples, Profile: &profile}); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	answer := bytes.TrimSuffix(encoded.Bytes(), []byte("\n"))
	// What imports must create: the answer goes into the create's dataset
	// as it is (benchmarkDatasetAnswerLimit).
	if len(answer) > benchmarkDatasetAnswerLimit {
		writeProductError(w, http.StatusBadRequest, ErrorBenchmarkDatasetTooLarge,
			fmt.Sprintf("the imported dataset is %d bytes as a benchmark carries it, over the %d a benchmark takes; import fewer samples", len(answer), benchmarkDatasetAnswerLimit),
			map[string]any{"bytes": len(answer), "limit": benchmarkDatasetAnswerLimit, "samples": len(samples)})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(answer, '\n'))
}
