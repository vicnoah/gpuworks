package proxy

import (
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// A presented API key the store could not check (a read failed, as it does
// while the control plane's database changes leader) is not an invalid key:
// the client is told to send the request again, not to replace its key.

// keyCheckRetryAfterSeconds is the Retry-After of a request whose key could
// not be checked. A leader change settles within seconds, and a cluster entry
// may already have sent the retry to another member.
const keyCheckRetryAfterSeconds = 2

// keyCheckLogInterval bounds the log of failed key checks to one line per
// interval: a store outage fails every request at once, and the line that is
// written counts the ones it stands for.
const keyCheckLogInterval = 10 * time.Second

// keyCheckLog is the rate limit of that log; the zero value logs the first
// failure.
type keyCheckLog struct {
	mu         sync.Mutex
	last       time.Time
	suppressed int
}

func (l *keyCheckLog) failed(log *slog.Logger, r *http.Request, err error) {
	l.mu.Lock()
	now := time.Now()
	if !l.last.IsZero() && now.Sub(l.last) < keyCheckLogInterval {
		l.suppressed++
		l.mu.Unlock()
		return
	}
	suppressed := l.suppressed
	l.last, l.suppressed = now, 0
	l.mu.Unlock()
	log.Warn("proxy could not check the API key; answered 503",
		"request_id", requestID(r), "path", r.URL.Path, "suppressed_since_last", suppressed, "err", err)
}
