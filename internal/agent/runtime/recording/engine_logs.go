package recording

import (
	"bytes"
	"context"
	"io"
	"os"
	"sync"
	"time"
)

// logPoll is how often a following reader looks for more of the log.
const logPoll = 50 * time.Millisecond

// engineLog is what a container's fake engine printed, if it had one: from
// the start of its last tail lines when tail is positive. Without follow the
// reader ends at what is there now; with it, it waits for more until the
// engine has ended and everything it printed was read, the reader is closed,
// or ctx ends.
func (d *Driver) engineLog(ctx context.Context, nameOrID string, follow bool, tail int) (io.ReadCloser, error) {
	d.mu.Lock()
	proc := d.engines[containerID(nameOrID)]
	d.mu.Unlock()
	if proc == nil || proc.log == "" {
		return nil, nil
	}
	data, err := os.ReadFile(proc.log)
	if err != nil {
		return nil, err
	}
	offset := tailOffset(data, tail)
	if !follow {
		return io.NopCloser(bytes.NewReader(data[offset:])), nil
	}
	f, err := os.Open(proc.log)
	if err != nil {
		return nil, err
	}
	if _, err := f.Seek(int64(offset), io.SeekStart); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &followReader{ctx: ctx, f: f, done: proc.done, closed: make(chan struct{})}, nil
}

// tailOffset is where the last tail lines of data begin; 0 for tail <= 0.
func tailOffset(data []byte, tail int) int {
	if tail <= 0 {
		return 0
	}
	end := len(data)
	if end > 0 && data[end-1] == '\n' {
		end--
	}
	for i := end - 1; i >= 0; i-- {
		if data[i] == '\n' {
			tail--
			if tail == 0 {
				return i + 1
			}
		}
	}
	return 0
}

// followReader reads a growing log file to its end, then waits for more.
type followReader struct {
	ctx    context.Context
	f      *os.File
	done   <-chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (r *followReader) Read(p []byte) (int, error) {
	for {
		n, err := r.f.Read(p)
		if n > 0 || (err != nil && err != io.EOF) {
			return n, err
		}
		select {
		case <-r.closed:
			return 0, io.EOF
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		case <-r.done:
			// The engine ended: one more read takes what it printed last.
			if n, err := r.f.Read(p); n > 0 {
				return n, nil
			} else if err != nil && err != io.EOF {
				return 0, err
			}
			return 0, io.EOF
		case <-time.After(logPoll):
		}
	}
}

func (r *followReader) Close() error {
	r.once.Do(func() { close(r.closed) })
	return r.f.Close()
}
