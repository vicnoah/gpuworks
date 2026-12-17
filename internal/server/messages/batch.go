package messages

// Batch codes about the models an input file names, when the batch was not
// given one model to send every request to. Both carry the models as a list
// for the client to join in its own language: {models} the first few names,
// {more} how many further ones the server found (the lookups stop at a few
// dozen unknown models, so it may be a lower bound).
const (
	// ErrorBatchFileModelsUnknown: no active deployment serves {models} (and
	// {more} more) that the input file's requests name.
	ErrorBatchFileModelsUnknown = "BATCH_FILE_MODELS_UNKNOWN"
	// WarningBatchFileModelsSleepHeld: the deployments serving {models} (and
	// {more} more) of the input file sleep by an operator's or a schedule's
	// order, which requests do not wake.
	WarningBatchFileModelsSleepHeld = "BATCH_FILE_MODELS_SLEEP_HELD"
	// WarningBatchFileModelsWait: the deployments serving {models} (and
	// {more} more) of the input file are {state} (offline, failed or
	// stopped); their requests wait until they serve.
	WarningBatchFileModelsWait = "BATCH_FILE_MODELS_WAIT"
	// ErrorBatchFileModelsEndpoint: the deployments serving {models} (and
	// {more} more) of the input file do not serve the batch's {endpoint}.
	ErrorBatchFileModelsEndpoint = "BATCH_FILE_MODELS_ENDPOINT"
)

// Batch file codes on a control-plane cluster, whose files' bytes are copied
// between the members by content (ADR 0120 decision 1).
const (
	// ErrorBatchFileNotReplicated: an uploaded file could not be copied to a
	// majority of the members in time; nothing was committed and the upload
	// may be sent again.
	ErrorBatchFileNotReplicated = "BATCH_FILE_NOT_REPLICATED"
	// ErrorBatchFileLost: no member is known to hold the content of
	// {file_id}, a file written before its digest was recorded.
	ErrorBatchFileLost = "BATCH_FILE_LOST"
	// ErrorBatchFileMemberUnavailable: the members that hold the content of
	// {file_id} do not answer now, after {members_tried} of them were tried;
	// the bytes are not lost and the request may be sent again.
	ErrorBatchFileMemberUnavailable = "BATCH_FILE_MEMBER_UNAVAILABLE"
)
