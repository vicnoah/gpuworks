package conn

import "context"

// requestStatus keeps at most one status collection running and retains one
// trailing request. Bursty catalog updates therefore cannot create an
// unbounded number of GPU probes or goroutines, while the final ref set is
// still observed after an in-flight collection completes. A trailing
// collection runs under the latest request's context: after a reconnect the
// old session's collection may still be running, and the new session's first
// report must not be collected under the context that reconnect cancelled.
func (c *Conn) requestStatus(ctx context.Context) {
	c.statusMu.Lock()
	c.statusCtx = ctx
	if c.statusRunning {
		c.statusTrailing = true
		c.statusMu.Unlock()
		return
	}
	c.statusRunning = true
	c.statusMu.Unlock()

	go func() {
		for {
			c.reportStatus(ctx)
			c.statusMu.Lock()
			if c.statusTrailing {
				c.statusTrailing = false
				ctx = c.statusCtx
				c.statusMu.Unlock()
				continue
			}
			c.statusRunning = false
			c.statusMu.Unlock()
			return
		}
	}()
}

// deferImageInventory makes the next status report go without the image
// inventory and request a full one as soon as it is sent. A connection's first
// report is what makes the node online with its GPUs; the inventory asks the
// runtime about every catalog image, which on a small node took minutes
// (udocker on one vCPU), and the server reads a report without images as
// "nothing new about images", keeping what it last knew.
func (c *Conn) deferImageInventory() {
	c.statusMu.Lock()
	c.statusImagesDeferred = true
	c.statusMu.Unlock()
}

// takeImageInventoryDeferral reports whether this status report is the one
// deferImageInventory asked for, and clears the request.
func (c *Conn) takeImageInventoryDeferral() bool {
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	deferred := c.statusImagesDeferred
	c.statusImagesDeferred = false
	return deferred
}
