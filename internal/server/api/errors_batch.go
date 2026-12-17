package api

// Batch codes (GET /batches, POST /batches, the Batch API's console side).
const (
	// ErrorBatchNotFound: no such batch, file or output file for the caller.
	ErrorBatchNotFound = "BATCH_NOT_FOUND"
	// ErrorBatchNotCancellable: the batch has finished or is assembling its
	// results ({status}).
	ErrorBatchNotCancellable = "BATCH_NOT_CANCELLABLE"
	// ErrorBatchFileInvalid: the uploaded file is not a valid batch input:
	// {line} of it (0 for the file as a whole), {reason} the check that failed
	// and {detail} its English text.
	ErrorBatchFileInvalid = "BATCH_FILE_INVALID"
	// ErrorBatchFileTooLarge: the file is over the {limit_mb} megabytes allowed.
	ErrorBatchFileTooLarge = "BATCH_FILE_TOO_LARGE"
	// ErrorBatchRequestInvalid: a field of the request ({field}) is not valid.
	ErrorBatchRequestInvalid = "BATCH_REQUEST_INVALID"
	// ErrorBatchModelUnknown: no active deployment serves the {model} the batch
	// was asked to send its requests to. Models a file's requests name are
	// refused with messages.ErrorBatchFileModelsUnknown instead.
	ErrorBatchModelUnknown = "BATCH_MODEL_UNKNOWN"
	// ErrorBatchModelEndpoint: the deployments serving the {model} the batch
	// was asked to send its requests to do not serve its {endpoint}.
	ErrorBatchModelEndpoint = "BATCH_MODEL_ENDPOINT"
)

// WarningBatchModelSleepHeld is the warning on a created batch whose {model}
// sleeps by an operator's or a schedule's order, which requests do not wake.
const WarningBatchModelSleepHeld = "BATCH_MODEL_SLEEP_HELD"

// WarningBatchModelWaits is the warning on a created batch whose {model} is
// {state} (offline, failed or stopped): its requests wait until it serves.
const WarningBatchModelWaits = "BATCH_MODEL_WAITS"
