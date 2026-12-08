//go:build linux && dqlite

package cluster

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"testing"

	"github.com/canonical/go-dqlite/v3/client"
	dqlitedriver "github.com/canonical/go-dqlite/v3/driver"
)

// The native wire protocol's message types the fixture reads (go-dqlite
// internal/protocol/constants.go). A message is an 8-byte header (body
// length in 8-byte words, type, schema, extra) and its body; a client opens
// every connection by sending the protocol version, 8 bytes.
const (
	wireRequestExec     = 5
	wireRequestQuery    = 6
	wireRequestExecSQL  = 8
	wireRequestQuerySQL = 9
	wireResponseFailure = 0
)

// checkpointRefusals stands between the driver and a real database node and
// answers the statements it is armed for the way the native gateway does
// while its checkpoint lock is held: a failure response, SQLITE_BUSY (5),
// "checkpoint in progress", sent instead of the request, which the node never
// sees. Everything else, the handshake and leader search included, goes to
// the node as it is, and its answers come back as they are.
type checkpointRefusals struct {
	mu sync.Mutex
	// match picks the statements to refuse: by its type and, for ExecSQL
	// and QuerySQL, its SQL text (a prepared statement's run carries none).
	match func(kind byte, sql string) bool
	// remaining is how many more matching statements are refused; negative
	// refuses them all.
	remaining int
	code      uint64
	message   string
	refused   int
	// forwarded counts, by SQL text, the ExecSQL and QuerySQL requests the
	// node received.
	forwarded map[string]int
}

func newCheckpointRefusals() *checkpointRefusals {
	return &checkpointRefusals{forwarded: map[string]int{}}
}

// arm refuses the next times statements match picks (negative: all of them)
// with the gateway's checkpoint answer.
func (r *checkpointRefusals) arm(match func(kind byte, sql string) bool, times int) {
	r.armWith(match, times, checkpointRefusalCode, checkpointRefusalMessage)
}

// armWith refuses with another failure, for answers that must not be sent
// again.
func (r *checkpointRefusals) armWith(match func(kind byte, sql string) bool, times int, code uint64, message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.match, r.remaining, r.code, r.message, r.refused = match, times, code, message, 0
}

func (r *checkpointRefusals) disarm() { r.arm(nil, 0) }

func (r *checkpointRefusals) refusedCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refused
}

func (r *checkpointRefusals) forwardedCount(sql string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.forwarded[sql]
}

// decide reports the failure to answer a request with, or nil to forward it.
func (r *checkpointRefusals) decide(kind byte, body []byte) []byte {
	sql := ""
	if (kind == wireRequestExecSQL || kind == wireRequestQuerySQL) && len(body) > 8 {
		text := body[8:]
		if end := bytes.IndexByte(text, 0); end >= 0 {
			sql = string(text[:end])
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.match != nil && r.remaining != 0 && r.match(kind, sql) {
		if r.remaining > 0 {
			r.remaining--
		}
		r.refused++
		return wireFailure(r.code, r.message)
	}
	if sql != "" {
		r.forwarded[sql]++
	}
	return nil
}

// wireFailure encodes a failure response: its code, then its message as a
// NUL-terminated string padded to a whole word.
func wireFailure(code uint64, message string) []byte {
	text := append([]byte(message), 0)
	for len(text)%8 != 0 {
		text = append(text, 0)
	}
	body := binary.LittleEndian.AppendUint64(nil, code)
	body = append(body, text...)
	header := make([]byte, 8)
	binary.LittleEndian.PutUint32(header[0:], uint32(len(body)/8))
	header[4] = wireResponseFailure
	return append(header, body...)
}

// dial connects to the node through the fixture.
func (r *checkpointRefusals) dial(ctx context.Context, address string) (net.Conn, error) {
	raw, err := client.DefaultDialFunc(ctx, address)
	if err != nil {
		return nil, err
	}
	actual := &completionActualWire{Conn: raw}
	caller, relay := net.Pipe()
	var toCaller sync.Mutex
	write := func(p []byte) error {
		toCaller.Lock()
		defer toCaller.Unlock()
		_, err := relay.Write(p)
		return err
	}
	go func() {
		defer actual.Close()
		defer relay.Close()
		buf := make([]byte, 65536)
		for {
			n, err := actual.Read(buf)
			if n > 0 && write(buf[:n]) != nil {
				return
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		defer actual.Close()
		defer relay.Close()
		version := make([]byte, 8)
		if _, err := io.ReadFull(relay, version); err != nil {
			return
		}
		if _, err := actual.Write(version); err != nil {
			return
		}
		header := make([]byte, 8)
		for {
			if _, err := io.ReadFull(relay, header); err != nil {
				return
			}
			body := make([]byte, int(binary.LittleEndian.Uint32(header[0:4]))*8)
			if _, err := io.ReadFull(relay, body); err != nil {
				return
			}
			if failure := r.decide(header[4], body); failure != nil {
				if write(failure) != nil {
					return
				}
				continue
			}
			if _, err := actual.Write(append(append([]byte(nil), header...), body...)); err != nil {
				return
			}
		}
	}()
	return &completionReplyWire{Conn: caller, actual: actual}, nil
}

// checkpointRefusingPool is the production pool (openTransactionSQL) on db,
// dialled through r. admission is the ordinary pool's writer queue.
func checkpointRefusingPool(t testing.TB, db *Database, name string, r *checkpointRefusals, admission bool) *sql.DB {
	t.Helper()
	seeds := client.NewInmemNodeStore()
	if err := seeds.Set(context.Background(), []client.NodeInfo{{ID: db.ID, Address: db.Address}}); err != nil {
		t.Fatal(err)
	}
	native, err := dqlitedriver.New(seeds, dqlitedriver.WithDialFunc(r.dial))
	if err != nil {
		t.Fatal(err)
	}
	connector, err := native.OpenConnector(name)
	if err != nil {
		t.Fatal(err)
	}
	pool := openTransactionSQL(connector, admission)
	t.Cleanup(func() {
		if err := pool.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})
	return pool
}

// sqlPrefix matches ExecSQL and QuerySQL requests whose text starts with
// prefix.
func sqlPrefix(prefix string) func(byte, string) bool {
	return func(kind byte, sql string) bool {
		return (kind == wireRequestExecSQL || kind == wireRequestQuerySQL) && len(sql) >= len(prefix) && sql[:len(prefix)] == prefix
	}
}
