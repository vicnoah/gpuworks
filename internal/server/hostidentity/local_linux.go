//go:build linux

package hostidentity

import "os"

// local reads the facts from the root file system, with the gaps filled
// from root's copies in the unit's copy directory (Load, CopyDirFrom).
func local() Facts { return Load(os.DirFS("/"), CopyDirFrom(os.Getenv(CopyDirEnv))) }
