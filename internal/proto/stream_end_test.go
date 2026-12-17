package proto

import "testing"

// How the reader of each stream kind tells a transfer that failed from one
// that ended normally. Adding a Stream* constant without saying how fails
// TestEveryStreamKindSaysHowItEnds; so does a new kind that cannot tell.
type streamEnd string

const (
	// endFrame: the writer's last frame on the stream says how it ended.
	endFrame streamEnd = "frame"
	// endReset: a failure resets the stream, so the reader gets an error,
	// never an EOF; success may add a status frame.
	endReset streamEnd = "reset"
	// endRPC: the outcome travels as an RPC answer on ctrl, not on the stream.
	endRPC streamEnd = "rpc"
	// endSession: the stream lives as long as the connection; it has no end
	// of its own to report.
	endSession streamEnd = "session"
	// endProxied: the bytes are an inner protocol that says how it ended
	// (HTTP over a tunnel).
	endProxied streamEnd = "proxied"
	// endSignal: the stream carries no payload; its arrival is the message.
	endSignal streamEnd = "signal"
	// endUnknown: the reader cannot tell a failed transfer from a complete
	// one. Kept only for the kinds listed in streamEndsUnknown.
	endUnknown streamEnd = "unknown"
)

var streamEnds = map[string]streamEnd{
	"StreamCtrl":      endSession,
	"StreamTelemetry": endSession,
	"StreamTunnel":    endProxied,
	// The agent's last line is a LogtailEnd frame on a server that
	// advertises CapLogtailEnd (logtail.go).
	"StreamLogtail":          endFrame,
	"StreamTerminal":         endFrame,
	"StreamAgentUpgrade":     endFrame,
	"StreamPeerRelaySend":    endRPC,
	"StreamPeerRelayReceive": endRPC,
	// The agent reports the loaded image on ctrl (ImageNodeStatus).
	"StreamImageWrite":      endRPC,
	"StreamStorageUpload":   endReset,
	"StreamStorageDownload": endReset,
	"StreamLaneRetire":      endSignal,

	"StreamModelRead":       endUnknown,
	"StreamModelWrite":      endUnknown,
	"StreamImageRead":       endUnknown,
	"StreamLargeFileRead":   endUnknown,
	"StreamDiagnosticsRead": endUnknown,
}

// streamEndsUnknown are the kinds whose reader cannot yet tell a failure from
// a complete transfer. The list only shrinks: a kind leaves it when its
// handler writes a frame or resets on failure. model.read, model.write and
// image.read have no opener on the server today; file.large_read and
// diagnostics.read rely on what the content itself shows.
var streamEndsUnknown = map[string]bool{
	"StreamModelRead":       true,
	"StreamModelWrite":      true,
	"StreamImageRead":       true,
	"StreamLargeFileRead":   true,
	"StreamDiagnosticsRead": true,
}

func TestEveryStreamKindSaysHowItEnds(t *testing.T) {
	declared := declaredStreamKinds(t)
	for name, kind := range declared {
		end, ok := streamEnds[name]
		if !ok {
			t.Errorf("%s = %q does not say how its reader tells a failed transfer from a complete one (streamEnds)", name, kind)
			continue
		}
		if end == endUnknown && !streamEndsUnknown[name] {
			t.Errorf("%s = %q: a new stream kind must let its reader tell a failure from a complete transfer", name, kind)
		}
		if end != endUnknown && streamEndsUnknown[name] {
			t.Errorf("%s now says how it ends; remove it from streamEndsUnknown", name)
		}
	}
	for name := range streamEnds {
		if _, ok := declared[name]; !ok {
			t.Errorf("streamEnds classifies undeclared stream %s", name)
		}
	}
}
