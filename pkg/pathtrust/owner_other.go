//go:build !unix

package pathtrust

import "io/fs"

// owner never knows who owns a file on a platform without Unix owners.
func owner(fs.FileInfo) (uid, gid int, links uint64, ok bool) { return 0, 0, 0, false }
