//go:build unix

package hostidentity

import "syscall"

// ownedBy is the fs.FileInfo.Sys of a file owned by uid, as os.DirFS
// reports it.
func ownedBy(uid uint32) any { return &syscall.Stat_t{Uid: uid} }
