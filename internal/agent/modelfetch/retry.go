package modelfetch

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"syscall"
	"time"
)

// RetryPolicy is how often and how patiently one address is retried after a
// transient transport failure, or a throttled answer (429/503, each retried
// after the wait it named, MaxThrottleWait at most), before the fetch moves
// on.
type RetryPolicy struct {
	// MaxAttempts bounds the attempts at an address while another address
	// remains to move to.
	MaxAttempts int
	// LastAttempts bounds them at the last address, where giving up ends the
	// download; stalls there are retried like any transient failure.
	LastAttempts   int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

// DefaultRetry bridges a short outage of one address: domestic hubs
// occasionally refuse TLS handshakes for a minute while large sibling files
// finish, which the last address is given 16 attempts to ride out. With
// another address to move to, six keep a bad mirror from holding a download
// for long.
var DefaultRetry = RetryPolicy{MaxAttempts: 6, LastAttempts: 16, InitialBackoff: time.Second, MaxBackoff: 15 * time.Second}

// isLocal reports a failure of this node's own disk: no address can fix it.
func isLocal(err error) bool {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) || errors.Is(err, syscall.EROFS) {
		return true
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return true
	}
	var linkErr *os.LinkError
	return errors.As(err, &linkErr)
}

// sleep is the wait between attempts; tests replace it to see the waits a
// fetch asks for without spending them.
var sleep = wait

func wait(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func nextBackoff(current, maximum time.Duration) time.Duration {
	if current <= 0 {
		return 0
	}
	next := current * 2
	if next < current {
		next = maximum
	}
	if maximum > 0 && next > maximum {
		return maximum
	}
	return next
}
