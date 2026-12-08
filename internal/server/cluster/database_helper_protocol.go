package cluster

// HelperProtocolVersion is the version of the contract between the server and
// the database process it starts: the command-line arguments, the one-line
// announcement, and the output of the offline operations. The database process
// states the version it speaks in its announcement, and the server starts only
// one that speaks this version. A change either side cannot ignore raises it.
const HelperProtocolVersion = 1

// HelperBinaryEnv names the environment variable that overrides where the
// server finds the database process, for tests and unusual layouts. Without
// it the process is the one installed beside the server executable. Code
// that starts the server or the database process on its own (an installer,
// a single-node conversion) sets the same variable.
const HelperBinaryEnv = "GPUWORKS_DQLITE_BIN"

// HelperExitLocalWriteFailed is the status a serving database process exits
// with after its Raft node stopped itself: a write of its own log failed (a
// full disk, a failing device) after the other voters had committed what it
// was writing, so the node can neither keep those entries nor go on without
// them. The service manager starts the member again; it loads what its disk
// holds and catches up from the leader once the disk takes writes. A server
// that does not know the status reports it as any other unexpected exit, so
// it is no part of the versioned contract and raises no version.
const HelperExitLocalWriteFailed = 75
