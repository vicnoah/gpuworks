package app

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/conn"
	"gpuworks.ai/gpuworks/internal/proto"
)

// Only connection evidence is aggregated. Keep three fixed lane slots rather
// than a growing map keyed by remote data. The same state survives reconnects.
type connectionEventGate struct {
	mu    sync.Mutex
	lanes [3]struct {
		key        string
		at         time.Time
		suppressed uint64
	}
}

type connectionEventHandler struct {
	next slog.Handler
	gate *connectionEventGate
}

func connectionDiagnosticLogger(log *slog.Logger) *slog.Logger {
	return slog.New(&connectionEventHandler{next: log.Handler(), gate: &connectionEventGate{}})
}

func (h *connectionEventHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *connectionEventHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message != "connection_event_v1" {
		return h.next.Handle(ctx, r)
	}
	var lane, stage, reason string
	r.Attrs(func(attr slog.Attr) bool {
		switch attr.Key {
		case "lane":
			lane = attr.Value.String()
		case "stage":
			stage = attr.Value.String()
		case "reason":
			reason = attr.Value.String()
		}
		return true
	})
	index := 0 // single lane, including accepted server_dial connections
	if lane == "ctrl" {
		index = 1
	} else if lane == "data" {
		index = 2
	}
	key := stage + ":" + reason
	h.gate.mu.Lock()
	slot := &h.gate.lanes[index]
	elapsed := r.Time.Sub(slot.at)
	if slot.key == key && !slot.at.IsZero() && elapsed >= 0 && elapsed < time.Minute {
		slot.suppressed++
		h.gate.mu.Unlock()
		return nil
	}
	if slot.suppressed != 0 {
		r.AddAttrs(slog.Uint64("suppressed_retries", slot.suppressed))
	}
	slot.key, slot.at, slot.suppressed = key, r.Time, 0
	h.gate.mu.Unlock()
	return h.next.Handle(ctx, r)
}

func (h *connectionEventHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &connectionEventHandler{next: h.next.WithAttrs(attrs), gate: h.gate}
}

func (h *connectionEventHandler) WithGroup(name string) slog.Handler {
	return &connectionEventHandler{next: h.next.WithGroup(name), gate: h.gate}
}

// connectionFailureReason is the controlled reason a connection ended for.
func connectionFailureReason(c *conn.Conn) string {
	if reason := proto.ConnectionValue(c.ConnectionReport(), "connection.reason"); reason != "" {
		return reason
	}
	return "transport"
}

// Log only controlled facts: the original error may echo a token, URL or an
// untrusted server rejection detail. Classification remains in conn.
func logConnectionFailure(log *slog.Logger, c *conn.Conn, rejected bool) {
	reason := connectionFailureReason(c)
	if rejected {
		if next := rejectionNextStep(reason); next != "" {
			log.Error("server rejected connection", "reason", reason, "next", next)
		} else {
			log.Error("server rejected connection", "reason", reason)
		}
	} else {
		log.Warn("connection ended", "reason", reason)
	}
}

// rejectionNextStep tells whoever reads the log on this host what to do about
// a refusal that retrying alone does not fix. The agent keeps retrying, so a
// node token the server learns again later still connects; until then the
// server refuses every attempt.
func rejectionNextStep(reason string) string {
	if reason == proto.RejectBadToken {
		return "the server does not know this agent's node token: if the node was removed or added again, uninstall this agent (gpuworks-agent uninstall) or reinstall it with the node's current install command; if another agent already serves this host, stop this one"
	}
	return ""
}

// logReconnect says when the agent connects again; when the server said when
// (conn.RetryLaterError), also that it did, with its status and refusal code.
func logReconnect(log *slog.Logger, d time.Duration, err error) {
	var later *conn.RetryLaterError
	if errors.As(err, &later) {
		log.Info("reconnecting", "in", d.String(), "server_asked", true, "status", later.Status, "refusal", later.Refusal)
		return
	}
	log.Info("reconnecting", "in", d.String())
}

// repeatedFailureLogEvery is how often a run of failed connects writes its
// warning. While the control plane refuses, the agent now retries every few
// seconds instead of every 30, and every warning also ships to the server's
// log center (selflog).
const repeatedFailureLogEvery = time.Minute

// repeatedFailureLog writes the warning for failed ctrl connects: a failure
// whose reason differs from the last line's, or that follows a session the
// server accepted, at once; others at most once every
// repeatedFailureLogEvery, saying how many it held back since the last line.
// A count still held back when the reason changes is written first, under
// the reason it was held back for. The reconnecting line, at Info, still
// says when each attempt comes.
type repeatedFailureLog struct {
	reason     string
	at         time.Time
	suppressed int
}

func (l *repeatedFailureLog) warn(log *slog.Logger, now time.Time, c *conn.Conn, registered bool) {
	l.warnReason(log, now, connectionFailureReason(c), registered)
}

func (l *repeatedFailureLog) warnReason(log *slog.Logger, now time.Time, reason string, registered bool) {
	same := reason == l.reason && !l.at.IsZero()
	if !registered && same && now.Sub(l.at) < repeatedFailureLogEvery {
		l.suppressed++
		return
	}
	if l.suppressed > 0 && !same {
		log.Warn("connection failures not logged", "reason", l.reason, "count", l.suppressed)
		l.suppressed = 0
	}
	if l.suppressed > 0 {
		log.Warn("connection ended", "reason", reason, "suppressed_since_last", l.suppressed)
	} else {
		log.Warn("connection ended", "reason", reason)
	}
	l.reason, l.at, l.suppressed = reason, now, 0
}
