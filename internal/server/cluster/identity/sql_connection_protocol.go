package identity

// SQLConnectionProtocol is the ALPN name a server offers when it dials a
// member's database port for SQL. Raft connections between database
// processes offer none. The database process reads it in the ClientHello to
// tell the two apart: a Raft connection's liveness limit grows with the
// storage tier, so that the election decides before the connection is cut,
// while an SQL connection keeps the fixed limit, so that a member that went
// dark inside a write transaction releases the leader's write lock within
// the membership grant's five seconds. Offering it changes nothing for a
// database process that does not read it: no ALPN is negotiated either way.
const SQLConnectionProtocol = "gpuworks-dqlite-sql"
