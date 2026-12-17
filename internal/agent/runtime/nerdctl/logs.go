package nerdctl

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"time"
)

// Logs returns the container's log stream.
func (d *Driver) Logs(ctx context.Context, id string, follow bool, tail int) (io.ReadCloser, error) {
	return d.logs(ctx, nil, id, follow, tail, time.Time{})
}

// StampedLogs returns the container's log stream with nerdctl's time of each
// line (`nerdctl logs --timestamps`), from since on (`--since`, inclusive).
func (d *Driver) StampedLogs(ctx context.Context, id string, follow bool, tail int, since time.Time) (io.ReadCloser, error) {
	return d.logs(ctx, []string{"--timestamps"}, id, follow, tail, since)
}

// logs runs `nerdctl logs`; since is written as seconds.nanoseconds, which
// nerdctl reads exactly (as docker does).
func (d *Driver) logs(ctx context.Context, extra []string, id string, follow bool, tail int, since time.Time) (io.ReadCloser, error) {
	args := append([]string{"-n", d.ns, "logs"}, extra...)
	if follow {
		args = append(args, "-f")
	}
	if tail > 0 {
		args = append(args, "--tail", strconv.Itoa(tail))
	}
	if !since.IsZero() {
		args = append(args, "--since", fmt.Sprintf("%d.%09d", since.Unix(), since.Nanosecond()))
	}
	args = append(args, id)
	cmd := exec.CommandContext(ctx, "nerdctl", args...)
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		err := cmd.Wait()
		_ = pw.CloseWithError(err)
	}()
	return &procReadCloser{pr: pr, cmd: cmd}, nil
}
