//go:build !unix

package hostidentity

import "io/fs"

// ownedByRoot knows no owner on other systems, where no root step fills a
// fact (local reads none from files).
func ownedByRoot(fs.FileInfo) bool { return false }
