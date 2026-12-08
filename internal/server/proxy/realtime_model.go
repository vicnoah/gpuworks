package proxy

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"sync"
)

// A realtime connection names its model twice: the query parameter the
// gateway routes by (rewriteModel renames it) and the model of the client's
// session.update event, which vLLM checks against the names it serves
// (entrypoints/speech_to_text/realtime/connection.py) and refuses with
// model_not_found when it is the public name of a deployment whose engine
// answers under another. Once the engine has accepted the upgrade, the
// gateway renames that field too in the client's frames, as it renames a
// request body's model: only the top-level model of a session.update event
// that names the public name the connection was routed by. Every other
// frame, and the engine's frames to the client, pass unchanged.
//
// The rewrite reads frames as RFC 6455 lays them out. The gateway removes
// the client's Sec-WebSocket-Extensions offer from the upgrade it forwards
// (rewriteModel), so no extension such as permessage-deflate, which browsers
// always offer and vLLM's server accepts, compresses the frames. A
// session.update is a short text message; one sent in fragments, or larger
// than realtimeEventLimit, is forwarded unchanged.

// realtimeEventLimit is the largest unfragmented text frame read for a
// session.update. Larger frames (appended audio) stream through unread.
const realtimeEventLimit = 64 << 10

// wrapRealtimeModel makes the upgraded connection of resp rename the model
// of the client's session.update from publicName to engineName. It reports
// whether it did.
func wrapRealtimeModel(resp *http.Response, engineName, publicName string) bool {
	if resp.StatusCode != http.StatusSwitchingProtocols || engineName == "" || publicName == "" || engineName == publicName {
		return false
	}
	backend, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		return false
	}
	encoded, _ := json.Marshal(engineName)
	resp.Body = &realtimeModelConn{ReadWriteCloser: backend, rename: realtimeRename{public: publicName, engine: encoded}}
	return true
}

// realtimeModelConn is the upgraded connection to the engine: what the
// client sends is written here and reaches the engine renamed; what the
// engine sends is read unchanged.
type realtimeModelConn struct {
	io.ReadWriteCloser
	mu     sync.Mutex
	rename realtimeRename
	frames frameRewriter
}

func (c *realtimeModelConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.frames.write(p, c.ReadWriteCloser, c.rename.apply); err != nil {
		return 0, err
	}
	return len(p), nil
}

// CloseWrite passes the client's half-close on, as the reverse proxy does
// when the connection supports it.
func (c *realtimeModelConn) CloseWrite() error {
	if closer, ok := c.ReadWriteCloser.(interface{ CloseWrite() error }); ok {
		return closer.CloseWrite()
	}
	return nil
}

// realtimeRename renames the model of one event.
type realtimeRename struct {
	public string
	engine []byte // the engine name as a JSON string
}

// apply returns event with its top-level model replaced, when event is a
// session.update naming the public name, or nil to leave it as it is.
func (r realtimeRename) apply(event []byte) []byte {
	var head struct {
		Type  string  `json:"type"`
		Model *string `json:"model"`
	}
	if json.Unmarshal(event, &head) != nil || head.Type != "session.update" || head.Model == nil || *head.Model != r.public {
		return nil
	}
	var out bytes.Buffer
	if rewriteJSONField(bytes.NewReader(event), &out, "model", r.engine, false) != nil {
		return nil
	}
	return out.Bytes()
}

// frameRewriter carries WebSocket frames from a client to the engine,
// handing each unfragmented text frame of at most realtimeEventLimit bytes
// to rename and passing everything else through as it arrives.
type frameRewriter struct {
	pending []byte // bytes of a frame not yet complete
	// through is how many payload bytes of the current frame still pass
	// through unread.
	through uint64
	// fragmented is set between the first and the final frame of a
	// fragmented message, whose frames all pass through.
	fragmented bool
}

// write consumes p, writing what goes to the engine to out.
func (f *frameRewriter) write(p []byte, out io.Writer, rename func([]byte) []byte) error {
	for len(p) > 0 {
		if f.through > 0 {
			n := min(uint64(len(p)), f.through)
			if _, err := out.Write(p[:n]); err != nil {
				return err
			}
			f.through -= n
			p = p[n:]
			continue
		}
		f.pending = append(f.pending, p...)
		header, ok := parseFrameHeader(f.pending)
		if !ok {
			return nil // the rest of the header comes with a later write
		}
		if !header.readable(f.fragmented) {
			f.track(header)
			if _, err := out.Write(f.pending[:header.size]); err != nil {
				return err
			}
			p, f.pending, f.through = f.pending[header.size:], nil, header.length
			continue
		}
		end := header.size + int(header.length)
		if len(f.pending) < end {
			return nil // the rest of the frame comes with a later write
		}
		frame := f.pending[:end]
		if renamed := rename(header.unmask(frame[header.size:])); renamed != nil {
			frame = header.encode(renamed)
		}
		if _, err := out.Write(frame); err != nil {
			return err
		}
		p, f.pending = f.pending[end:], nil
	}
	return nil
}

// track follows fragmented messages across frames that pass through.
func (f *frameRewriter) track(h frameHeader) {
	if h.opcode >= 0x8 {
		return // a control frame may come between fragments
	}
	f.fragmented = !h.fin
}

// opText is the opcode of a text frame.
const opText = 0x1

// frameHeader is a parsed WebSocket frame header.
type frameHeader struct {
	fin, masked bool
	rsv, opcode byte
	maskKey     [4]byte
	length      uint64 // payload length
	size        int    // header length in bytes
}

// parseFrameHeader parses the header at the start of b; ok is false until b
// holds all of it.
func parseFrameHeader(b []byte) (frameHeader, bool) {
	if len(b) < 2 {
		return frameHeader{}, false
	}
	h := frameHeader{fin: b[0]&0x80 != 0, rsv: b[0] & 0x70, opcode: b[0] & 0x0f, masked: b[1]&0x80 != 0, size: 2}
	switch n := uint64(b[1] & 0x7f); n {
	case 126:
		if len(b) < 4 {
			return frameHeader{}, false
		}
		h.length, h.size = uint64(binary.BigEndian.Uint16(b[2:4])), 4
	case 127:
		if len(b) < 10 {
			return frameHeader{}, false
		}
		h.length, h.size = binary.BigEndian.Uint64(b[2:10]), 10
	default:
		h.length = n
	}
	if h.masked {
		if len(b) < h.size+4 {
			return frameHeader{}, false
		}
		copy(h.maskKey[:], b[h.size:h.size+4])
		h.size += 4
	}
	return h, true
}

// readable reports whether the frame is one the rewrite reads: a whole,
// masked text message without extension bits, small enough to hold.
func (h frameHeader) readable(fragmented bool) bool {
	return !fragmented && h.fin && h.masked && h.rsv == 0 && h.opcode == opText && h.length <= realtimeEventLimit
}

// unmask returns the payload unmasked, in a copy.
func (h frameHeader) unmask(payload []byte) []byte {
	out := make([]byte, len(payload))
	for i := range payload {
		out[i] = payload[i] ^ h.maskKey[i%4]
	}
	return out
}

// encode is a final masked text frame carrying payload, under h's mask key.
func (h frameHeader) encode(payload []byte) []byte {
	frame := []byte{0x80 | opText}
	switch n := len(payload); {
	case n < 126:
		frame = append(frame, 0x80|byte(n))
	case n <= 0xffff:
		frame = append(frame, 0x80|126, byte(n>>8), byte(n))
	default:
		frame = append(frame, 0x80|127)
		frame = binary.BigEndian.AppendUint64(frame, uint64(n))
	}
	frame = append(frame, h.maskKey[:]...)
	for i := range payload {
		frame = append(frame, payload[i]^h.maskKey[i%4])
	}
	return frame
}
