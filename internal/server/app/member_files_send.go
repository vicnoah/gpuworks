//go:build linux && dqlite

package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"
)

// The sending end of a member file stream (member_files.go,
// docs/adr/0123-member-file-stream.md): it asks what the member holds, sends
// the rest piece by piece, each within its own deadline, and starts again
// from what the member holds after any failure.

// sendMemberFile is Host.SendMemberFile on a cluster member.
func (a *App) sendMemberFile(ctx context.Context, member uint64, name, path, digest string, progress func(held, size int64)) error {
	runtime, ok := a.ha.(*memberRuntime)
	if !ok || runtime.bundle == nil {
		return ErrNotClusterMember
	}
	if runtime.forward == nil {
		return ErrMemberRouteNotReady
	}
	return runtime.forward.sendFile(ctx, member, name, path, digest, progress)
}

// sendFile streams the file at path to module name on member: it asks what
// the member holds, sends the rest piece by piece, and starts again from
// what the member holds after any failure.
func (f *memberForward) sendFile(ctx context.Context, member uint64, name, path, digest string, progress func(held, size int64)) error {
	if !moduleName.MatchString(name) || !memberFileDigest.MatchString(digest) {
		return errors.New("a member file is named by its module and its lower-case SHA-256")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	size := info.Size()
	if !info.Mode().IsRegular() || size <= 0 || size > MemberFileLimit {
		return fmt.Errorf("a member file is a regular file of 1 to %d bytes", MemberFileLimit)
	}
	if got, err := memberFileSHA256(path); err != nil || got != digest {
		return fmt.Errorf("the file at %s does not match its SHA-256 %s", path, digest)
	}
	f.mu.Lock()
	configured := f.peerTLS != nil
	f.mu.Unlock()
	if !configured {
		return ErrMemberRouteNotReady
	}
	piece := make([]byte, memberFileChunk)
	failures := 0
	var last error
	fail := func(err error) error {
		last, failures = err, failures+1
		if failures >= memberFileAttempts {
			return fmt.Errorf("%w: member %d: %d attempts in a row failed, the last: %v", ErrMemberUnreachable, member, failures, last)
		}
		wait := memberFileBackoff << min(failures-1, 4)
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		held, complete, err := f.fileHeld(ctx, member, name, digest)
		if err != nil {
			if errors.Is(err, errMemberFileNoReceiver) {
				return fmt.Errorf("%w: member %d receives no files for %s", ErrMemberUnreachable, member, name)
			}
			if stop := fail(err); stop != nil {
				return stop
			}
			continue
		}
		if progress != nil {
			progress(held, size)
		}
		if complete {
			return nil
		}
		if held > size {
			return fmt.Errorf("%w: member %d holds more of %s than the file has", ErrMemberFileRefused, member, digest)
		}
		for {
			// A member that holds every byte but stopped before keeping the
			// file is sent the last piece again, which completes it.
			at := held
			if at == size {
				at = size - min(int64(len(piece)), size)
			}
			n, err := file.ReadAt(piece[:min(int64(len(piece)), size-at)], at)
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			next, done, err := f.filePiece(ctx, member, name, digest, at, size, piece[:n])
			if err != nil {
				var refused *memberFileRefusal
				if errors.As(err, &refused) && !refused.again() {
					return fmt.Errorf("%w: member %d: %s", ErrMemberFileRefused, member, refused.reason)
				}
				last = err
				break
			}
			if next > held {
				failures = 0
			}
			held = next
			if progress != nil {
				progress(held, size)
			}
			if done {
				return nil
			}
		}
		if stop := fail(last); stop != nil {
			return stop
		}
	}
}

var errMemberFileNoReceiver = errors.New("the member receives no such files")

// memberFilePieceDeadline is how long a piece of n bytes may go unanswered;
// last says it completes a file of size bytes.
func memberFilePieceDeadline(n int64, last bool, size int64) time.Duration {
	d := memberFilePieceFloor + time.Duration(n*int64(time.Second)/memberFilePieceRate)
	if last {
		d += memberFileAcceptance + time.Duration(size*int64(time.Second)/memberFileCheckRate)
	}
	return d
}

// memberFileRefusal is a member's answer that it did not keep a piece.
type memberFileRefusal struct{ reason string }

func (r *memberFileRefusal) Error() string { return "file not kept: " + r.reason }

// again reports whether sending again can succeed: a piece or a file that
// arrived damaged can, and so can a file that waits for another file the
// module is taking, or for its module to be able to decide; a module's
// refusal or a member without room on its disk cannot.
func (r *memberFileRefusal) again() bool {
	return r.reason == memberFileChunkDamaged || r.reason == memberFileWholeDamaged || r.reason == memberFilePartialsFull || r.reason == memberFileNotNow
}

// newFileRequest is a request on member's file path for name and digest,
// addressed to the route as it is now: a member that came back elsewhere
// is reached there.
func (f *memberForward) newFileRequest(ctx context.Context, member uint64, method, name, digest string, body io.Reader) (*http.Request, error) {
	f.mu.Lock()
	address := f.routes[member]
	f.mu.Unlock()
	if address == "" {
		return nil, fmt.Errorf("%w: member %d has no route", ErrMemberUnreachable, member)
	}
	return http.NewRequestWithContext(ctx, method, "https://"+address+memberFilePrefix+name+"/"+digest, body)
}

func (f *memberForward) roundTrip(member uint64, req *http.Request) (*http.Response, error) {
	proxy := f.proxyTo(member)
	if proxy == nil {
		return nil, fmt.Errorf("%w: member %d has no route", ErrMemberUnreachable, member)
	}
	return proxy.Transport.RoundTrip(req)
}

// fileHeld asks member what it holds of the file, within
// memberFileHeadTimeout.
func (f *memberForward) fileHeld(ctx context.Context, member uint64, name, digest string) (int64, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, memberFileHeadTimeout)
	defer cancel()
	req, err := f.newFileRequest(ctx, member, http.MethodHead, name, digest, nil)
	if err != nil {
		return 0, false, err
	}
	resp, err := f.roundTrip(member, req)
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return 0, false, errMemberFileNoReceiver
	default:
		return 0, false, fmt.Errorf("member %d answered %d", member, resp.StatusCode)
	}
	held, err := strconv.ParseInt(resp.Header.Get(memberFileHeldHeader), 10, 64)
	if err != nil || held < 0 {
		return 0, false, fmt.Errorf("member %d did not say what it holds", member)
	}
	return held, resp.Header.Get(memberFileCompleteHeader) == "1", nil
}

// filePiece sends one piece at offset and returns what the member holds
// after it, and whether that is the whole file kept by the module.
func (f *memberForward) filePiece(ctx context.Context, member uint64, name, digest string, offset, size int64, piece []byte) (int64, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, memberFilePieceDeadline(int64(len(piece)), offset+int64(len(piece)) == size, size))
	defer cancel()
	resp, err := f.pieceRequest(ctx, member, name, digest, offset, size, piece)
	if err != nil {
		return offset, false, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	held, heldErr := strconv.ParseInt(resp.Header.Get(memberFileHeldHeader), 10, 64)
	switch {
	case resp.StatusCode == http.StatusNoContent && heldErr == nil:
		return held, false, nil
	case (resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusOK) && resp.Header.Get(memberFileCompleteHeader) == "1":
		return size, true, nil
	case resp.StatusCode == http.StatusConflict && heldErr == nil:
		// The member's copy ends elsewhere: go on from there.
		return held, false, nil
	case resp.Header.Get(memberFileRefusalHeader) != "":
		return offset, false, &memberFileRefusal{reason: resp.Header.Get(memberFileRefusalHeader)}
	default:
		return offset, false, fmt.Errorf("member %d answered %d to a piece", member, resp.StatusCode)
	}
}

func (f *memberForward) pieceRequest(ctx context.Context, member uint64, name, digest string, offset, size int64, piece []byte) (*http.Response, error) {
	req, err := f.newFileRequest(ctx, member, http.MethodPut, name, digest, bytes.NewReader(piece))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(piece)
	req.ContentLength = int64(len(piece))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set(memberFileOffsetHeader, strconv.FormatInt(offset, 10))
	req.Header.Set(memberFileSizeHeader, strconv.FormatInt(size, 10))
	req.Header.Set(memberFileChunkHeader, hex.EncodeToString(sum[:]))
	return f.roundTrip(member, req)
}
