package docker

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
	return d.logs(ctx, logsArgs(nil, id, follow, tail, time.Time{}))
}

// StampedLogs returns the container's log stream with docker's time of each
// line (`docker logs --timestamps`), from since on (`--since`, inclusive).
func (d *Driver) StampedLogs(ctx context.Context, id string, follow bool, tail int, since time.Time) (io.ReadCloser, error) {
	return d.logs(ctx, logsArgs([]string{"--timestamps"}, id, follow, tail, since))
}

// logsArgs is the argv of `docker logs` (nerdctl takes the same flags).
// since is written as seconds.nanoseconds, a form both CLIs read exactly.
func logsArgs(extra []string, id string, follow bool, tail int, since time.Time) []string {
	args := append([]string{"logs"}, extra...)
	if follow {
		args = append(args, "-f")
	}
	if tail > 0 {
		args = append(args, "--tail", strconv.Itoa(tail))
	}
	if !since.IsZero() {
		args = append(args, "--since", fmt.Sprintf("%d.%09d", since.Unix(), since.Nanosecond()))
	}
	return append(args, id)
}

func (d *Driver) logs(ctx context.Context, args []string) (io.ReadCloser, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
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
