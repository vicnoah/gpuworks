//go:build linux && dqlite

package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gpuworks.ai/gpuworks/internal/server/store"
)

// The member route's file paths (member_files.go,
// docs/adr/0123-member-file-stream.md):
//
//	HEAD /_member/file/<module>/<sha256>  what the member holds
//	PUT  /_member/file/<module>/<sha256>  one piece, appended at its offset
//
// Like every path on the route they are served only for a member's own
// call, to an admitted member's certificate, by the member they reach.
const memberFilePrefix = memberRoutePrefix + "file/"

const (
	// memberFileHeldHeader is how many bytes of the file the member holds;
	// memberFileCompleteHeader is "1" when it holds the whole file.
	memberFileHeldHeader     = "X-Gpuworks-File-Held"
	memberFileCompleteHeader = "X-Gpuworks-File-Complete"
	// A piece states where it goes, the file's whole size and its own
	// SHA-256.
	memberFileOffsetHeader = "X-Gpuworks-File-Offset"
	memberFileSizeHeader   = "X-Gpuworks-File-Size"
	memberFileChunkHeader  = "X-Gpuworks-File-Chunk-Sha256"
	// memberFileRefusalHeader names why a piece or the file was not kept.
	memberFileRefusalHeader = "X-Gpuworks-File-Refusal"
	// A partial copy is <sha256>.part; a copy checked whole and handed to
	// the module, which has not accepted it yet, is <sha256>.checked.
	memberFilePart    = ".part"
	memberFileChecked = ".checked"
)

// Why a member did not keep a piece or a file. Damaged pieces and a whole
// file that does not match are worth sending again; the others are not.
const (
	memberFileChunkDamaged = "chunk_digest"
	memberFileWholeDamaged = "file_digest"
	memberFileModuleRefuse = "refused"
	memberFileTooLarge     = "too_large"
	memberFileNoRoom       = "no_space"
	// memberFileNotNow: the module could not decide on the file now; the
	// checked copy is kept and the next transfer hands it over again.
	memberFileNotNow = "not_now"
	// memberFilePartialsFull: another file is arriving for the module,
	// which takes one at a time.
	memberFilePartialsFull = "partials_full"
)

var (
	// memberFileChunk is the size of the pieces a file is sent in, and
	// memberFileChunkLimit the largest piece a member accepts.
	memberFileChunk      = 4 << 20
	memberFileChunkLimit = 16 << 20
	// memberFileReserve is the room a member keeps free beyond the rest of
	// a file it receives.
	memberFileReserve int64 = 64 << 20
	// memberFileAttempts is how many failures in a row a transfer takes
	// before it gives up; a piece the member keeps resets the count.
	memberFileAttempts = 8
	memberFileBackoff  = 500 * time.Millisecond
	// memberFilePartialAge is how long another file's partial copy goes
	// unwritten before a new file for the module removes it.
	memberFilePartialAge = 5 * time.Minute
	// A piece is answered within memberFilePieceFloor plus its size at
	// memberFilePieceRate, and the piece that completes the file within
	// memberFileAcceptance more plus the file's size at memberFileCheckRate
	// (the receiver checks it whole and its module accepts it before it
	// answers); what does not answer by then is a failed attempt. A
	// question of what the member holds is answered within
	// memberFileHeadTimeout.
	memberFilePieceFloor  = 15 * time.Second
	memberFilePieceRate   = int64(1 << 20)
	memberFileAcceptance  = 2 * time.Minute
	memberFileCheckRate   = int64(64 << 20)
	memberFileHeadTimeout = 10 * time.Second
	// memberFileDecision bounds the module's decision on a whole file; it
	// runs on its own time, not the sender's.
	memberFileDecision = 10 * time.Minute
	// memberFileBeforeFirstWrite is called after a file's first piece
	// passed the one-file check and before it is written; tests hold a
	// piece there.
	memberFileBeforeFirstWrite func(digest string)
	// memberFileBeforeReceived is called after a whole copy is checked and
	// before its module is handed it; tests stop a member there.
	memberFileBeforeReceived func(digest string)
	// memberFileFree reports the bytes free for an unprivileged writer in
	// dir; tests replace it.
	memberFileFree = func(dir string) (int64, error) {
		var st syscall.Statfs_t
		if err := syscall.Statfs(dir, &st); err != nil {
			return 0, err
		}
		return int64(st.Bavail) * int64(st.Bsize), nil
	}
)

// memberFileLocks keeps one piece of one file written at a time, and one
// file starting per module (memberFileModuleLock). A piece that finds its
// file's lock taken waits for it: the piece that holds it may be the one
// whose module is deciding the file, and the waiting piece is answered with
// what that decision left. writers records which member wrote each file's
// last piece, in memory: after a restart a copy is only reclaimed by age.
type memberFileLocks struct {
	mu      sync.Mutex
	busy    map[string]chan struct{}
	writers map[string]string
}

// memberFileModuleLock prefixes a module's lock among the file locks; a
// file's key is <module>/<sha256>, which never starts with it.
const memberFileModuleLock = "module:"

// wroteBy records that sender wrote name's file digest; "" forgets it.
func (l *memberFileLocks) wroteBy(name, digest, sender string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if sender == "" {
		delete(l.writers, name+"/"+digest)
		return
	}
	if l.writers == nil {
		l.writers = map[string]string{}
	}
	l.writers[name+"/"+digest] = sender
}

// writer is the member that wrote name's file digest last, "" when unknown.
func (l *memberFileLocks) writer(name, digest string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.writers[name+"/"+digest]
}

// memberFileSender names the member that sent r: the SHA-256 of its
// certificate's public key, which the member route has already verified.
func memberFileSender(r *http.Request) string {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return ""
	}
	sum := sha256.Sum256(r.TLS.PeerCertificates[0].RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// take waits for key's lock until ctx ends; false when it ended first.
func (l *memberFileLocks) take(ctx context.Context, key string) bool {
	for {
		l.mu.Lock()
		if l.busy == nil {
			l.busy = map[string]chan struct{}{}
		}
		held, taken := l.busy[key]
		if !taken {
			l.busy[key] = make(chan struct{})
			l.mu.Unlock()
			return true
		}
		l.mu.Unlock()
		select {
		case <-held:
		case <-ctx.Done():
			return false
		}
	}
}

// tryTake takes key's lock only if it is free.
func (l *memberFileLocks) tryTake(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.busy == nil {
		l.busy = map[string]chan struct{}{}
	}
	if _, taken := l.busy[key]; taken {
		return false
	}
	l.busy[key] = make(chan struct{})
	return true
}

func (l *memberFileLocks) give(key string) {
	l.mu.Lock()
	if held, taken := l.busy[key]; taken {
		close(held)
		delete(l.busy, key)
	}
	l.mu.Unlock()
}

// serveFile answers a peer's HEAD or PUT on a file path.
func (f *memberForward) serveFile(w http.ResponseWriter, r *http.Request) {
	if memberCallOf(r.Context()) != memberCallOwn {
		http.NotFound(w, r)
		return
	}
	name, digest, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, memberFilePrefix), "/")
	f.mu.Lock()
	files := f.files
	f.mu.Unlock()
	var receiver MemberFileReceiver
	known := false
	if ok && files != nil && moduleName.MatchString(name) && memberFileDigest.MatchString(digest) {
		receiver, known = files(name)
	}
	if !known {
		http.Error(w, "nothing on this member receives that", http.StatusNotFound)
		return
	}
	if err := os.MkdirAll(receiver.Dir, 0o700); err != nil {
		http.Error(w, "the member cannot keep files", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodHead:
		held, complete, _ := memberFileHeld(receiver.Dir, digest)
		memberFileAnswerHeld(w, held, complete)
		w.WriteHeader(http.StatusOK)
	case http.MethodPut:
		// The connection's admission was decided once, when it opened
		// (memberPeer). A piece writes up to memberFileChunkLimit bytes, so
		// every piece asks again: a member revoked meanwhile writes no more
		// on a connection it already holds.
		if status := f.admitPiece(r); status != 0 {
			http.Error(w, "member is not admitted", status)
			return
		}
		f.receivePiece(w, r, name, digest, receiver)
	default:
		w.Header().Set("Allow", "HEAD, PUT")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// memberFileHeld is how many bytes of digest dir holds, whether that is the
// whole file kept, and the path of the copy it holds. A copy that was
// checked whole but not yet accepted by its module (<sha256>.checked, left
// by a member that stopped between the two) counts as every byte held and
// not kept, as a partial copy that holds them all does: the next piece
// completes it.
func memberFileHeld(dir, digest string) (int64, bool, string) {
	for _, held := range []struct {
		name     string
		complete bool
	}{{digest, true}, {digest + memberFileChecked, false}, {digest + memberFilePart, false}} {
		path := filepath.Join(dir, held.name)
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
			return info.Size(), held.complete, path
		}
	}
	return 0, false, filepath.Join(dir, digest+memberFilePart)
}

func memberFileAnswerHeld(w http.ResponseWriter, held int64, complete bool) {
	w.Header().Set(memberFileHeldHeader, strconv.FormatInt(held, 10))
	if complete {
		w.Header().Set(memberFileCompleteHeader, "1")
	}
}

func refuseMemberFile(w http.ResponseWriter, status int, reason string) {
	w.Header().Set(memberFileRefusalHeader, reason)
	http.Error(w, "file not kept: "+reason, status)
}

// receivePiece appends one checked piece at the offset it names. The last
// piece makes the file whole: it is checked against its name, kept under
// it and handed to the module.
func (f *memberForward) receivePiece(w http.ResponseWriter, r *http.Request, name, digest string, receiver MemberFileReceiver) {
	offset, errOffset := strconv.ParseInt(r.Header.Get(memberFileOffsetHeader), 10, 64)
	size, errSize := strconv.ParseInt(r.Header.Get(memberFileSizeHeader), 10, 64)
	want := r.Header.Get(memberFileChunkHeader)
	if errOffset != nil || errSize != nil || offset < 0 || size <= 0 || !memberFileDigest.MatchString(want) ||
		r.ContentLength <= 0 || r.ContentLength > int64(memberFileChunkLimit) || offset+r.ContentLength > size {
		http.Error(w, "invalid file piece", http.StatusBadRequest)
		return
	}
	if size > receiver.MaxBytes {
		refuseMemberFile(w, http.StatusRequestEntityTooLarge, memberFileTooLarge)
		return
	}
	key := name + "/" + digest
	if !f.fileLocks.take(r.Context(), key) {
		http.Error(w, "another piece of this file is being written", http.StatusConflict)
		return
	}
	defer f.fileLocks.give(key)
	held, complete, copy := memberFileHeld(receiver.Dir, digest)
	switch {
	case complete:
		memberFileAnswerHeld(w, held, true)
		w.WriteHeader(http.StatusOK)
		return
	case held == size:
		// Every byte arrived before, but the member stopped before its
		// module accepted the file: whatever piece comes, the file is
		// checked and handed over now.
		f.completePiece(w, r, receiver, digest, copy, held)
		return
	}
	if offset != held {
		memberFileAnswerHeld(w, held, false)
		http.Error(w, "the piece does not start where the member's copy ends", http.StatusConflict)
		return
	}
	piece, err := io.ReadAll(io.LimitReader(r.Body, int64(memberFileChunkLimit)+1))
	if err != nil {
		http.Error(w, "the piece did not arrive", http.StatusBadRequest)
		return
	}
	sum := sha256.Sum256(piece)
	if int64(len(piece)) != r.ContentLength || hex.EncodeToString(sum[:]) != want {
		memberFileAnswerHeld(w, held, false)
		refuseMemberFile(w, http.StatusUnprocessableEntity, memberFileChunkDamaged)
		return
	}
	if free, err := memberFileFree(receiver.Dir); err != nil || free < size-held+memberFileReserve {
		refuseMemberFile(w, http.StatusInsufficientStorage, memberFileNoRoom)
		return
	}
	sender := memberFileSender(r)
	if held == 0 {
		// The check that no other file is arriving and the first piece's
		// write are one step: the module's lock is held across both, so two
		// first pieces of different files cannot both pass the check.
		moduleKey := memberFileModuleLock + name
		if !f.fileLocks.take(r.Context(), moduleKey) {
			http.Error(w, "another file is starting for this module", http.StatusConflict)
			return
		}
		defer f.fileLocks.give(moduleKey)
		if f.otherFileArriving(r.Context(), name, receiver, digest, sender) {
			// The module takes one file at a time; the other file's copy is
			// removed once it goes unwritten, so this is worth sending again.
			refuseMemberFile(w, http.StatusConflict, memberFilePartialsFull)
			return
		}
		if memberFileBeforeFirstWrite != nil {
			memberFileBeforeFirstWrite(digest)
		}
	}
	if err := appendMemberFilePiece(copy, piece); err != nil {
		http.Error(w, "the piece could not be written", http.StatusServiceUnavailable)
		return
	}
	f.fileLocks.wroteBy(name, digest, sender)
	held += int64(len(piece))
	if held < size {
		memberFileAnswerHeld(w, held, false)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	f.completePiece(w, r, receiver, digest, copy, held)
}

func (f *memberForward) completePiece(w http.ResponseWriter, r *http.Request, receiver MemberFileReceiver, digest, copy string, held int64) {
	reason := completeMemberFile(r.Context(), receiver, digest, copy)
	if reason == memberFileNotNow {
		memberFileAnswerHeld(w, held, false)
		refuseMemberFile(w, http.StatusServiceUnavailable, reason)
		return
	}
	if reason != "" {
		refuseMemberFile(w, http.StatusUnprocessableEntity, reason)
		return
	}
	memberFileAnswerHeld(w, held, true)
	w.WriteHeader(http.StatusCreated)
}

func appendMemberFilePiece(part string, piece []byte) error {
	file, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(piece); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// completeMemberFile checks the whole copy against its name and hands it to
// the module under <sha256>.checked; only once the module accepted it is it
// renamed to <sha256>, the name that answers "kept". A member that stops in
// between leaves the checked copy, which the next piece hands over again
// (memberFileHeld). It returns why the file was not kept, or "".
func completeMemberFile(ctx context.Context, receiver MemberFileReceiver, digest, copy string) string {
	got, err := memberFileSHA256(copy)
	if err != nil || got != digest {
		// What is held cannot become the file: the next transfer starts over.
		_ = os.Remove(copy)
		return memberFileWholeDamaged
	}
	checked := filepath.Join(receiver.Dir, digest+memberFileChecked)
	if copy != checked {
		if err := os.Rename(copy, checked); err != nil {
			_ = os.Remove(copy)
			return memberFileWholeDamaged
		}
		syncDir(receiver.Dir)
	}
	if memberFileBeforeReceived != nil {
		memberFileBeforeReceived(digest)
	}
	// The module decides on its own time: the sender's deadline for this
	// piece ending says nothing about the file, so it does not cancel the
	// module's check.
	decide, cancel := context.WithTimeout(context.WithoutCancel(ctx), memberFileDecision)
	err = receiver.Received(decide, digest, checked)
	cancel()
	switch {
	case errors.Is(err, ErrMemberFileNotNow):
		// The module cannot decide now; the checked copy stays and the
		// next transfer hands it over again.
		return memberFileNotNow
	case err != nil:
		_ = os.Remove(checked)
		return memberFileModuleRefuse
	}
	if err := os.Rename(checked, filepath.Join(receiver.Dir, digest)); err != nil && !errors.Is(err, os.ErrNotExist) {
		// The module accepted a file the mechanism cannot keep: say so, and
		// let the next transfer hand it over again. A module that moved
		// the file away keeps it itself.
		return memberFileWholeDamaged
	}
	syncDir(receiver.Dir)
	return ""
}

// admitPiece asks again whether the member that sent r is admitted; 0 when
// it is, else the status to answer: 503 when the question brought no answer
// (the next piece asks again), 403 when the member is not admitted.
func (f *memberForward) admitPiece(r *http.Request) int {
	f.mu.Lock()
	authorize := f.authorize
	f.mu.Unlock()
	if authorize == nil || r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return http.StatusForbidden
	}
	if err := authorize(r.Context(), r.TLS.PeerCertificates[0]); err != nil {
		if store.GrantUndecided.Unanswered(err) {
			return http.StatusServiceUnavailable
		}
		return http.StatusForbidden
	}
	return 0
}

// otherFileArriving reports whether another file is arriving for the
// module: a partial or checked copy of another SHA-256 that a piece wrote
// within memberFilePartialAge, or that a piece is writing now. A module
// takes one file at a time, so its partial copies never hold more than one
// file's bytes: two transfers that each passed the free-space check cannot
// fill the disk together. A copy no piece is writing is removed when it is
// older, or when sender is the member that wrote it: a member that starts
// another file has given that one up. A piece of the given-up file may
// still be in flight when the member starts the next one: its lock is
// waited for, up to memberFileHeadTimeout, before the copy goes. The caller
// holds the module's lock.
func (f *memberForward) otherFileArriving(ctx context.Context, name string, receiver MemberFileReceiver, digest, sender string) bool {
	entries, err := os.ReadDir(receiver.Dir)
	if err != nil {
		return true
	}
	for _, entry := range entries {
		other, partial := strings.CutSuffix(entry.Name(), memberFilePart)
		if !partial {
			other, partial = strings.CutSuffix(entry.Name(), memberFileChecked)
		}
		if !partial || other == digest || !memberFileDigest.MatchString(other) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		key := name + "/" + other
		// A copy the same member was sending, which now starts another
		// file, was given up by it: it goes at once. Another member's goes
		// once it was unwritten for memberFilePartialAge.
		abandoned := sender != "" && f.fileLocks.writer(name, other) == sender
		if !abandoned && (time.Since(info.ModTime()) < memberFilePartialAge || !f.fileLocks.tryTake(key)) {
			return true
		}
		if abandoned && !f.takeGivenUp(ctx, key) {
			return true
		}
		removed := os.Remove(filepath.Join(receiver.Dir, entry.Name())) == nil || !fileExists(filepath.Join(receiver.Dir, entry.Name()))
		if removed {
			f.fileLocks.wroteBy(name, other, "")
		}
		f.fileLocks.give(key)
		if !removed {
			return true
		}
	}
	return false
}

// takeGivenUp waits for the lock of a file its sender gave up, which its
// last piece in flight may still hold, up to memberFileHeadTimeout.
func (f *memberForward) takeGivenUp(ctx context.Context, key string) bool {
	wait, cancel := context.WithTimeout(ctx, memberFileHeadTimeout)
	defer cancel()
	return f.fileLocks.take(wait, key)
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func memberFileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

// memberFileDigest is the form of a file's name: a lower-case SHA-256.
var memberFileDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// memberFileReceiver is the receiver module name registered, if any.
func (a *App) memberFileReceiver(name string) (MemberFileReceiver, bool) {
	if a == nil || a.ext == nil {
		return MemberFileReceiver{}, false
	}
	receiver, ok := a.ext.files[name]
	return receiver, ok
}
