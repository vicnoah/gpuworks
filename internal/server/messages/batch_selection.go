package messages

// A batch operation's refusals of the request as a whole, its scope
// (docs/dev/batch-operations.md). What one item of the batch meets is its
// own action's code, carried on that item.
const (
	// ErrorBatchSelectionEmpty: the scope has nothing in it.
	ErrorBatchSelectionEmpty = "BATCH_SELECTION_EMPTY"
	// ErrorBatchSelectionTooLarge: the scope holds {count} resources, more
	// than the batch's {limit}; nothing is done, not even the first {limit}.
	ErrorBatchSelectionTooLarge = "BATCH_SELECTION_TOO_LARGE"
	// ErrorBatchSelectionChanged: the filter now matches {matched} resources,
	// not the {expected} the user confirmed; nothing is done.
	ErrorBatchSelectionChanged = "BATCH_SELECTION_CHANGED"
)
