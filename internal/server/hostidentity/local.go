package hostidentity

import "sync"

// Local is this machine's facts, read once per process: the machine does
// not change while the server runs, and root's copies are in place before
// the service starts (ExecStartPre). The server reads it as it starts, so
// what the copies held then stays its facts whatever later happens to
// them. Reading it costs a few small file reads (an ioreg call on macOS),
// never a request's worth of work.
var Local = sync.OnceValue(local)
