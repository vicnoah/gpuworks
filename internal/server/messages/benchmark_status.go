package messages

// Refused benchmark status reports. An executor reports the status of the
// runs it executes; a report from any other node changes nothing.
const (
	// ErrorBenchmarkStatusNodeMismatch: a benchmark status report came from
	// a node that does not run the evaluation (an agent naming a
	// server-started run, or a node other than the run's load node), so it
	// was refused and changed nothing. Param run: the evaluation id.
	ErrorBenchmarkStatusNodeMismatch = "BENCHMARK_STATUS_NODE_MISMATCH"
)
