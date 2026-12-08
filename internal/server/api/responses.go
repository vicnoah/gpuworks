package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/diagnostics"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
)

func writeJSON(w http.ResponseWriter, code int, v any) {
	if resp, ok := v.(*dto.EvaluateResponse); ok {
		prepareEvaluateResponse(w, resp)
	}
	// Encoding can fail for persisted RawMessage values, before any bytes
	// reach the writer. Do not commit a successful status until it succeeds.
	body, err := json.Marshal(v)
	if err != nil {
		code = http.StatusInternalServerError
		body = []byte(`{"code":"` + ErrorResponseEncodingFailed + `","error":"response data could not be encoded as JSON"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(append(body, '\n'))
}

// WriteError answers err as the API does: a product error with its stable
// code and params, any other error with its text and its status's generic
// code (messages.GenericErrorCode). It is for a handler in
// front of the router (the experience environment's guard), so a refusal
// there reads like one from the API.
func WriteError(w http.ResponseWriter, status int, err error) { writeErr(w, status, err) }

func writeErr(w http.ResponseWriter, code int, err error) { writeErrWith(w, code, err, nil) }

// writeErrWith is writeErr with extra top-level fields beside the code,
// text and params, for a refusal that carries what the client needs to
// show (the impact of an unconfirmed plugin uninstall).
func writeErrWith(w http.ResponseWriter, code int, err error, extra map[string]any) {
	// Both mean "not here, now": a closed member, or a follower asked for a
	// write only the scheduling leader may commit. Nothing committed, so 503
	// tells the client it may send the request again, instead of surfacing a
	// server error for a healthy cluster; the entry does not replay it.
	if errors.Is(err, store.ErrBusinessWritesClosed) || errors.Is(err, store.ErrStaleSchedulingGeneration) {
		code = http.StatusServiceUnavailable
	}
	var productErr *messages.ProductError
	if !errors.As(err, &productErr) && store.IsStorageFull(err) {
		// Which write it was matters less than where the room ran out: the
		// server's own disk, which no retry or input fixes.
		err = messages.WrapProductError(ErrorServerStorageFull, "the server's disk is full; free space on the server host and retry: "+err.Error(), serverStorageParams(w), err)
		code = http.StatusInsufficientStorage
	}
	// Both mean "not here, now": a closed member, or a follower asked for a
	// write only the scheduling leader may commit. 503 tells the client it may
	// send the request again instead of surfacing a server error for a healthy
	// cluster; the entry does not replay it. So does a statement the cluster
	// database leader refused for a checkpoint for longer than the storage
	// tier waits: it did not run.
	if errors.Is(err, store.ErrBusinessWritesClosed) || errors.Is(err, store.ErrStaleSchedulingGeneration) ||
		checkpointBusy(err) {
		code = http.StatusServiceUnavailable
	}
	response := map[string]any{"error": err.Error()}
	report := boundedDiagnosticReport(diagnosticsFromError(err))
	if report != nil {
		response["diagnostics"] = report
	}
	// An error without a code of its own gets its status's generic code, so
	// every error response has one; its text keeps the detail.
	errorCode, errorParams := messages.HTTPErrorCode(code, err)
	response["code"] = errorCode
	w.Header().Set(usageErrorHeader, errorCode)
	if len(errorParams) > 0 {
		response["params"] = errorParams
	}
	noted := errorParams
	if summary := diagnosticLogSummary(report); summary != nil {
		noted = make(map[string]any, len(errorParams)+1)
		for key, value := range errorParams {
			noted[key] = value
		}
		noted["diagnostics"] = summary
	}
	for key, value := range extra {
		response[key] = value
	}
	noteProductError(w, errorCode, noted)
	writeJSON(w, code, response)
}

// serverStorageParams are SERVER_STORAGE_FULL's params: the data directory
// and its filesystem's size and room, read with statfs, which writes nothing
// and so still answers on a full disk. Nil when no writer in w's chain knows
// the directory.
func serverStorageParams(w http.ResponseWriter) map[string]any {
	dir := ""
	for w != nil && dir == "" {
		if d, ok := w.(serverDataDirWriter); ok {
			dir = d.ServerDataDir()
			break
		}
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		w = unwrapper.Unwrap()
	}
	if dir == "" {
		return nil
	}
	params := map[string]any{"path": dir}
	if total, avail, err := diagnostics.FilesystemUsage(dir); err == nil {
		params["total_bytes"], params["available_bytes"] = total, avail
	}
	return params
}

// serverDataDirWriter is a response writer that knows the answering server's
// data directory (the server's access log).
type serverDataDirWriter interface {
	ServerDataDir() string
}

// productErrorNoter is a response writer that records the product error a
// response carries: the server's access log, which writes the code and its
// parameters on the request's line, so a refusal's reason outlives the
// response the client may have dismissed.
type productErrorNoter interface {
	NoteProductError(code string, params map[string]any)
}

// credentialNoter is a response writer that records the credential a
// request used: the server's access log, which writes it on the request's
// line next to the client address. signIn marks a request that opened the
// session it names, whose line carries the address whatever the method.
type credentialNoter interface {
	NoteCredential(ref string, signIn bool)
}

// noteCredential hands ref to the first writer in w's wrapping chain that
// records it.
func noteCredential(w http.ResponseWriter, ref string, signIn bool) {
	for w != nil {
		if noter, ok := w.(credentialNoter); ok {
			noter.NoteCredential(ref, signIn)
			return
		}
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = unwrapper.Unwrap()
	}
}

// noteProductError hands code and params to the first writer in w's wrapping
// chain that records them.
func noteProductError(w http.ResponseWriter, code string, params map[string]any) {
	for w != nil {
		if noter, ok := w.(productErrorNoter); ok {
			noter.NoteProductError(code, params)
			return
		}
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = unwrapper.Unwrap()
	}
}

// errStreamingUnsupported answers a streaming route whose response writer
// cannot flush.
var errStreamingUnsupported = errors.New("streaming unsupported")

// checkpointBusy is CLUSTER_DATABASE_CHECKPOINT_BUSY: the cluster database
// leader refused a statement for a checkpoint for as long as the storage
// tier waits, and the statement never ran.
func checkpointBusy(err error) bool {
	var product *messages.ProductError
	return errors.As(err, &product) && product.Code() == messages.ErrorClusterDatabaseCheckpointBusy
}
