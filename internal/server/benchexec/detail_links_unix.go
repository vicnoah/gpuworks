//go:build unix

package benchexec

import (
	"os"
	"syscall"
)

// fileLinkCount reports how many names info's file has.
func fileLinkCount(info os.FileInfo) (uint64, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(stat.Nlink), true // Nlink is uint16 on darwin, uint64 on linux
}
