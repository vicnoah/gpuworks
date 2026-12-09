package batch

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"time"
)

// HeldInputNotHere is the code an unfinished batch carries while its input
// file is not on this server's disk (Config.FilesElsewhere): the batch is
// neither started nor failed, and the executor that finds the file clears
// it.
const HeldInputNotHere = "input_file_not_on_member"

// holdRecheck spaces the looks of a held batch for its input file.
const holdRecheck = time.Minute

// awaitInput holds a batch whose input file is not here until the file is,
// and reports whether the batch is to be executed now. It holds no executor
// slot while it waits. What needs no input file is not held: a cancelled
// batch ends as cancelled and a batch past its completion window as expired,
// each with the results this server has. It reports false as well when the
// batch ended elsewhere or the service stops.
func (s *Service) awaitInput(ctx context.Context, b Batch, h *handle) bool {
	cancelled := h.cancel
	for {
		path, err := s.filePath(b.InputFileID)
		if err != nil {
			return true // the executor reports a malformed id as it always has
		}
		_, err = os.Stat(path)
		if !errors.Is(err, fs.ErrNotExist) {
			if b.ErrorCode == HeldInputNotHere {
				if err := s.repo.Hold(b.ID, "", ""); err != nil {
					s.cfg.Log.Warn("batch: clear the hold", "batch", b.ID, "err", err)
				}
			}
			return true
		}
		now := s.cfg.Clock.Now()
		switch {
		case b.Status == StatusCancelling:
			(&run{svc: s, b: b, h: h}).endWithoutInput(StatusCancelled)
			return false
		case !b.ExpiresAt.After(now):
			(&run{svc: s, b: b, h: h}).endWithoutInput(StatusExpired)
			return false
		}
		if b.ErrorCode != HeldInputNotHere {
			s.cfg.Log.Warn("batch: held: the input file is not on this server", "batch", b.ID, "file", b.InputFileID)
			if err := s.repo.Hold(b.ID, HeldInputNotHere, "the input file is not on this server's disk; the batch resumes where its file is"); err != nil {
				s.cfg.Log.Warn("batch: hold", "batch", b.ID, "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-cancelled:
			cancelled = nil // RequestCancel wrote the status; the next read sees it
		case <-s.cfg.Clock.After(min(b.ExpiresAt.Sub(now), holdRecheck)):
		}
		fresh, err := s.repo.GetBatch(b.TenantID, b.ID)
		if err != nil || Terminal(fresh.Status) {
			return false
		}
		b = fresh
	}
}

// endWithoutInput ends a batch that is not executed here as status
// (cancelled or expired) with the results this server holds of it. Without
// the input file the requests that have no result get no line of their own.
func (r *run) endWithoutInput(status string) {
	p, err := openPartial(r.svc.partialPath(r.b.ID), r.b.CheckpointOffset)
	if err != nil {
		r.fail(r.svc.cfg.Clock.Now(), "results_unreadable", "the partial results cannot be read: "+err.Error())
		return
	}
	r.p = p
	_ = p.close()
	r.finish(status)
}
