//go:build linux && dqlite

package app

import (
	"context"
	"errors"
	"os"
	"time"
)

// errMaterialTransferDigestMismatch is a receiver's refusal of bytes whose
// SHA-256 is not the one it was asked to store.
var errMaterialTransferDigestMismatch = errors.New("material transfer digest mismatch")

// materialLocalDigestMismatch is a pass that copied one of this member's own
// files into its replica store and found bytes other than the ones its scan
// hashed. The fields say whether the file changed between the scan and the
// copy (GWKS-835): the scan's size, modification time and digest beside the
// file's current ones. The pass still fails as before; this only explains it.
type materialLocalDigestMismatch struct {
	Class          MaterialClass
	Path           string
	ScanSHA256     string
	ScanSize       int64
	ScanModTime    time.Time
	CurrentSHA256  string // "" when not read again (size or time already differ) or unreadable
	CurrentSize    int64  // -1 when the file is gone or unreadable
	CurrentModTime time.Time
	err            error
}

func (e *materialLocalDigestMismatch) Error() string { return e.err.Error() }
func (e *materialLocalDigestMismatch) Unwrap() error { return e.err }

// newMaterialLocalDigestMismatch records what the file is now. It hashes the
// file again only when its size and time still match the scan's (a material
// can be large); a read that fails leaves the current fields unknown.
func newMaterialLocalDigestMismatch(ctx context.Context, file MaterialFile, err error) *materialLocalDigestMismatch {
	mismatch := &materialLocalDigestMismatch{Class: file.Class, Path: file.Path, ScanSHA256: file.SHA256,
		ScanSize: file.ScanSize, ScanModTime: file.ScanModTime, CurrentSize: -1, err: err}
	if info, statErr := os.Lstat(file.Path); statErr == nil && info.Mode().IsRegular() {
		mismatch.CurrentSize, mismatch.CurrentModTime = info.Size(), info.ModTime()
		if info.Size() != file.ScanSize || !info.ModTime().Equal(file.ScanModTime) {
			return mismatch
		}
		if digest, hashErr := hashMaterialFile(ctx, file.Path); hashErr == nil {
			mismatch.CurrentSHA256 = digest
		}
	}
	return mismatch
}

// materialLocalDigestMismatchFields are the structured log fields of a
// mismatch in err, or none.
func materialLocalDigestMismatchFields(err error) []any {
	var mismatch *materialLocalDigestMismatch
	if !errors.As(err, &mismatch) {
		return nil
	}
	return []any{"failure_stage", string(passStagePersistLocalDigestMismatch),
		"material_class", string(mismatch.Class), "material_path", mismatch.Path,
		"scan_sha256", mismatch.ScanSHA256, "scan_size", mismatch.ScanSize, "scan_mtime", mismatch.ScanModTime,
		"current_sha256", mismatch.CurrentSHA256, "current_size", mismatch.CurrentSize, "current_mtime", mismatch.CurrentModTime}
}
