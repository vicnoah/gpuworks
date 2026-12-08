//go:build unix

package hostidentity

import (
	"io/fs"
	"syscall"
)

// ownedByRoot reports whether fi, as an fs.FS over the host returns it, is
// owned by uid 0.
func ownedByRoot(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == 0
}
