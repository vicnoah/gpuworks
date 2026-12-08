package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// A module streams a file to the same module on another member of the
// control-plane cluster (docs/adr/0123-member-file-stream.md). The file
// travels over the member route, in pieces each checked against its own
// SHA-256, and is accepted only whole and matching the SHA-256 it is named
// by. A transfer that stops part way resumes from what the receiver holds.

// MemberFileLimit bounds one file a module streams to another member.
const MemberFileLimit int64 = 4 << 30

// ErrMemberFileNotNow is what a module's Received returns, wrapped or not,
// when it cannot decide on a file now (a fact it needs cannot be read): the
// checked copy is kept, the sender is told to try again, and the next
// transfer hands the file over again without sending its bytes.
var ErrMemberFileNotNow = errors.New("the module cannot decide on the file now")

// ErrMemberFileRefused: the member received the file but did not keep it.
// Its module refused it, the whole file did not match its SHA-256, or the
// member had no room for it. Sending it again gets the same answer until
// what the receiver found changes.
var ErrMemberFileRefused = errors.New("the member refused the file")

// MemberFileReceiver is where a module keeps the files other members stream
// to it (Host.ReceiveMemberFiles).
type MemberFileReceiver struct {
	// Dir is the module's directory for them, an absolute path inside the
	// server's data directory. A file arrives as <sha256>.part, is handed
	// to Received as <sha256>.checked and is kept as <sha256> once Received
	// accepted it; files named so are this mechanism's.
	Dir string
	// MaxBytes bounds one file, at most MemberFileLimit. The module takes
	// one file at a time, so its partial copies never hold more.
	MaxBytes int64
	// Received is called once a file is whole and matches its SHA-256,
	// with its path in Dir (<sha256>.checked), on a context of its own
	// (the sender's deadline does not cancel it). ErrMemberFileNotNow keeps
	// the file for the next transfer; any other error refuses it: it is
	// removed and the sender gets ErrMemberFileRefused. Otherwise it
	// is renamed to <sha256>, unless Received moved it away, and a later
	// transfer of the same SHA-256 is answered complete while it is there.
	// Until Received returns no sender is told the file is held; a member
	// that stops before that is handed it again by the next transfer.
	Received func(ctx context.Context, digest, path string) error
}

// ReceiveMemberFiles makes receiver where the files other members stream to
// this module land. A module registers one receiver; on a single server
// nothing is ever streamed to it.
func (h *Host) ReceiveMemberFiles(receiver MemberFileReceiver) {
	h.mustBeOpen("ReceiveMemberFiles")
	if receiver.Received == nil {
		panic(fmt.Sprintf("extension %s: ReceiveMemberFiles without Received", h.name))
	}
	if receiver.MaxBytes <= 0 || receiver.MaxBytes > MemberFileLimit {
		panic(fmt.Sprintf("extension %s: ReceiveMemberFiles MaxBytes %d is not in (0, %d]", h.name, receiver.MaxBytes, MemberFileLimit))
	}
	if !insideDir(h.dataDir, receiver.Dir) {
		panic(fmt.Sprintf("extension %s: ReceiveMemberFiles directory %q is not inside the data directory", h.name, receiver.Dir))
	}
	if h.reg.files == nil {
		h.reg.files = map[string]MemberFileReceiver{}
	}
	if _, dup := h.reg.files[h.name]; dup {
		panic(fmt.Sprintf("extension %s: ReceiveMemberFiles called twice", h.name))
	}
	receiver.Dir = filepath.Clean(receiver.Dir)
	h.reg.files[h.name] = receiver
}

// SendMemberFile streams the file at path, whose SHA-256 is digest, to this
// module on another member of the control-plane cluster; member is a
// ClusterObservedMember's ID. It returns once the member holds the file
// whole, checked and accepted by its module, or once ctx ends. Pieces that
// arrive damaged are sent again, and a transfer the member or the route
// interrupted resumes from what the member holds. progress, when not nil,
// is told how many bytes the member holds after each piece.
//
// A single server answers ErrNotClusterMember, a member whose route to the
// others is not up ErrMemberRouteNotReady, a member that is down or whose
// build has no receiver for the module ErrMemberUnreachable, and a member
// that did not keep the file ErrMemberFileRefused. A local file that does
// not match digest is not sent.
func (h *Host) SendMemberFile(ctx context.Context, member uint64, path, digest string, progress func(held, size int64)) error {
	if h.app == nil {
		return ErrNotClusterMember
	}
	return h.app.sendMemberFile(ctx, member, h.name, path, digest, progress)
}

// insideDir reports whether path is an absolute path strictly inside dir.
func insideDir(dir, path string) bool {
	if dir == "" || !filepath.IsAbs(path) {
		return false
	}
	base, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(base, filepath.Clean(path))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
