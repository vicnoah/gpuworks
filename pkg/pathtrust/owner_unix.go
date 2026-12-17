//go:build unix

package pathtrust

import (
	"io/fs"
	"syscall"
)

// owner is the uid, gid and link count of info, false where info does not
// carry them.
func owner(info fs.FileInfo) (uid, gid int, links uint64, ok bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, 0, false
	}
	return int(stat.Uid), int(stat.Gid), uint64(stat.Nlink), true
}
