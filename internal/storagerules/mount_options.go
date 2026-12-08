package storagerules

import (
	"fmt"
	"strings"
)

// MaxMountOptionsLen is the longest a storage's mount options may be when it
// is saved (CheckMountOptionsLen), the size of the storages column that holds
// them. Only saving checks it: a storage saved before the limit keeps
// mounting with its options (ADR 0116 decision 2).
const MaxMountOptionsLen = 255

// MaxEffectiveMountOptionsLen is the longest EffectiveMountOptions returns:
// a storage's options and the defaults it may add ("rw," and ",noatime"), the
// size of the column that holds what a node mounted with.
const MaxEffectiveMountOptionsLen = MaxMountOptionsLen + len("rw,") + len(",noatime")

// EffectiveMountOptions is what the agent passes to mount -o for a storage's
// options: rw unless they choose ro or rw, and noatime unless they choose
// another access time mode. The agent mounts with it and the server compares
// what a node mounted with against it, so the defaults are written once (ADR
// 0116).
func EffectiveMountOptions(user string) (string, error) {
	v, err := ValidateMountOptions(user)
	if err != nil {
		return "", err
	}
	if v == "" {
		return "rw,noatime", nil
	}
	items := strings.Split(v, ",")
	has := map[string]bool{}
	for _, it := range items {
		n, _, _ := strings.Cut(it, "=")
		has[n] = true
	}
	if !has["rw"] && !has["ro"] {
		items = append([]string{"rw"}, items...)
	}
	if !has["noatime"] && !has["atime"] && !has["relatime"] && !has["strictatime"] {
		items = append(items, "noatime")
	}
	return strings.Join(items, ","), nil
}

// CheckMountOptionsLen refuses options that are longer than
// MaxMountOptionsLen once normalized (ValidateMountOptions). Saving a storage
// checks it; mounting does not.
func CheckMountOptionsLen(normalized string) error {
	if len(normalized) > MaxMountOptionsLen {
		return fmt.Errorf("mount options are %d characters long, at most %d are allowed", len(normalized), MaxMountOptionsLen)
	}
	return nil
}
