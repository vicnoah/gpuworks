package cluster

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/server/cluster/identity"
)

// QuorumProof describes one barrier and its committed voter configuration.
// It is a transport response, not a cached or durable admission decision.
type QuorumProof struct {
	Term               uint64
	Index              uint64
	ConfigurationIndex uint64
	LeaderID           uint64
	Members            []Member
}

const quorumProofMaxBody = 64 * 1024

// ReadQuorumProof requests the repository's barrier-capable cluster wire format.
// The supplied dial must authenticate and pin the intended member transport.
// Old servers and ordinary cluster responses are refused without fallback.
func ReadQuorumProof(parent context.Context, address string, dial func(context.Context, string) (net.Conn, error)) (QuorumProof, error) {
	// CLUSTER format 2: no SQL or leader-discovery request.
	body, err := askCluster(parent, address, dial, 2, 2, "quorum proof")
	if err != nil {
		return QuorumProof{}, err
	}
	proof, err := decodeQuorumProof(body)
	if err != nil {
		return QuorumProof{}, err
	}
	return proof, nil
}

// NodeFailure is the failure a database node answered a CLUSTER question
// with, rather than an answer. Question names the question, Code is the
// node's error code and Message its text, which is shown, never parsed.
type NodeFailure struct {
	Question string
	Code     uint64
	Message  string
}

func (f *NodeFailure) Error() string {
	return fmt.Sprintf("%s server failure %d: %s", f.Question, f.Code, f.Message)
}

// ClusterQuestionLimit bounds one question on a database port (the quorum
// proof, a member's Raft progress), whatever the caller's deadline.
const ClusterQuestionLimit = 5 * time.Second

// askCluster asks one CLUSTER question of the given format on a connection of
// its own, bounded by ClusterQuestionLimit, and returns the body of a SERVERS answer with the
// given schema; a failure the node answers with is returned as an error. The
// connection is closed before it returns. what names the question in errors.
func askCluster(parent context.Context, address string, dial func(context.Context, string) (net.Conn, error), format uint64, schema byte, what string) (body []byte, result error) {
	if dial == nil {
		return nil, fmt.Errorf("%s requires an authenticated dialer", what)
	}
	ctx, cancel := context.WithTimeout(parent, ClusterQuestionLimit)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conn, err := dial(ctx, address)
	if err != nil || conn == nil {
		var closeErr error
		if conn != nil {
			closeErr = conn.Close()
		}
		if err == nil {
			err = fmt.Errorf("%s dial returned no connection", what)
		}
		return nil, errors.Join(err, ctx.Err(), closeErr)
	}

	// Cancellation owns the actual Close. A return waits for that callback,
	// including a blocked Close, before exposing its answer or error.
	var once sync.Once
	var closeErr error
	closeConn := func() { once.Do(func() { closeErr = conn.Close() }) }
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(closed)
		closeConn()
	})
	defer func() {
		if !stop() {
			<-closed
		}
		closeConn()
		ctxErr := ctx.Err()
		if ctxErr == nil && errors.Is(result, os.ErrDeadlineExceeded) {
			// The connection's deadline is the context's (below), and its
			// timer can fire before the context's: the question ran out of
			// its time either way.
			ctxErr = context.DeadlineExceeded
		}
		result = errors.Join(result, ctxErr, closeErr)
		if result != nil {
			body = nil
		}
	}()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}

	// Literal protocol-v1 handshake, then CLUSTER with one body word (the
	// format): request type 16, schema/extra zero.
	request := []byte{
		1, 0, 0, 0, 0, 0, 0, 0,
		1, 0, 0, 0, 16, 0, 0, 0,
	}
	request = binary.LittleEndian.AppendUint64(request, format)
	for offset := 0; offset < len(request); offset += 8 {
		n, err := conn.Write(request[offset : offset+8])
		if n != 8 {
			err = errors.Join(err, io.ErrShortWrite)
		}
		if err != nil {
			return nil, fmt.Errorf("write %s request: %w", what, err)
		}
	}
	var header [8]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return nil, fmt.Errorf("read %s header: %w", what, err)
	}
	words := binary.LittleEndian.Uint32(header[:4])
	if words == 0 || words > quorumProofMaxBody/8 {
		return nil, fmt.Errorf("%s response body is outside its size bound", what)
	}
	responseType, responseSchema := header[4], header[5]
	if binary.LittleEndian.Uint16(header[6:]) != 0 || !((responseType == 3 && responseSchema == schema) || (responseType == 0 && responseSchema == 0)) {
		return nil, fmt.Errorf("unsupported %s response type %d schema %d extra %d", what, responseType, responseSchema, binary.LittleEndian.Uint16(header[6:]))
	}
	body = make([]byte, int(words)*8)
	if _, err := io.ReadFull(conn, body); err != nil {
		return nil, fmt.Errorf("read %s body: %w", what, err)
	}
	if responseType == 0 {
		return nil, decodeClusterFailure(body, what)
	}
	return body, nil
}

func decodeQuorumProof(body []byte) (QuorumProof, error) {
	proof := QuorumProof{}
	offset := 0
	values := make([]uint64, 6)
	for i := range values {
		value, err := quorumProofWord(body, &offset)
		if err != nil {
			return proof, err
		}
		values[i] = value
	}
	if values[0] != 1 || values[1] == 0 || values[2] == 0 || values[3] == 0 || values[3] > values[2] || values[4] == 0 || values[5] == 0 || values[5] > 512 {
		return proof, errors.New("invalid quorum proof barrier or configuration")
	}
	proof.Term, proof.Index, proof.ConfigurationIndex, proof.LeaderID = values[1], values[2], values[3], values[4]
	proof.Members = make([]Member, 0, int(values[5]))
	ids := make(map[uint64]bool)
	addresses := make(map[string]bool)
	leaderVoter := false
	for i := uint64(0); i < values[5]; i++ {
		id, err := quorumProofWord(body, &offset)
		if err != nil {
			return QuorumProof{}, err
		}
		address, err := quorumProofString(body, &offset, 1024)
		if err != nil {
			return QuorumProof{}, err
		}
		role, err := quorumProofWord(body, &offset)
		if err != nil {
			return QuorumProof{}, err
		}
		canonical, canonicalErr := identity.NormalizeMemberAddress(address)
		if id == 0 || ids[id] || addresses[address] || canonicalErr != nil || canonical != address || role > 2 {
			return QuorumProof{}, errors.New("invalid or duplicate quorum proof member")
		}
		roleName := []string{"voter", "stand-by", "spare"}[role]
		ids[id], addresses[address] = true, true
		proof.Members = append(proof.Members, Member{ID: id, Address: address, Role: roleName})
		if id == proof.LeaderID && role == 0 {
			leaderVoter = true
		}
	}
	if offset != len(body) || !leaderVoter {
		return QuorumProof{}, errors.New("quorum proof has trailing data or no voter leader")
	}
	return proof, nil
}

func decodeClusterFailure(body []byte, what string) error {
	offset := 0
	code, err := quorumProofWord(body, &offset)
	if err != nil {
		return err
	}
	message, err := quorumProofString(body, &offset, quorumProofMaxBody-8)
	if err != nil {
		return err
	}
	if offset != len(body) {
		return fmt.Errorf("%s failure has trailing data", what)
	}
	return &NodeFailure{Question: what, Code: code, Message: message}
}

func quorumProofWord(body []byte, offset *int) (uint64, error) {
	if len(body)-*offset < 8 {
		return 0, io.ErrUnexpectedEOF
	}
	word := binary.LittleEndian.Uint64(body[*offset : *offset+8])
	*offset += 8
	return word, nil
}

func quorumProofString(body []byte, offset *int, maximum int) (string, error) {
	remaining := body[*offset:]
	search := remaining
	if len(search) > maximum+1 {
		search = search[:maximum+1]
	}
	end := bytes.IndexByte(search, 0)
	if end < 0 {
		return "", errors.New("quorum proof string is unterminated or exceeds its bound")
	}
	padded := (end + 1 + 7) &^ 7
	if padded > len(remaining) {
		return "", io.ErrUnexpectedEOF
	}
	for _, value := range remaining[end:padded] {
		if value != 0 {
			return "", errors.New("quorum proof string has nonzero padding")
		}
	}
	*offset += padded
	return string(remaining[:end]), nil
}
