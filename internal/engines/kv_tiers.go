package engines

import (
	"regexp"
	"strconv"
)

// KVTierSupport is what an image's engine build declares about one of
// vLLM's native KV offload tiers (ADR 0098). The vocabulary is closed; the
// empty value is "not declared", which keeps the platform's behaviour from
// before declarations existed.
type KVTierSupport string

const (
	KVTierUndeclared  KVTierSupport = ""
	KVTierSupported   KVTierSupport = "supported"
	KVTierUnsupported KVTierSupport = "unsupported"
)

// Valid reports whether s is one of the declared values or undeclared.
func (s KVTierSupport) Valid() bool {
	switch s {
	case KVTierUndeclared, KVTierSupported, KVTierUnsupported:
		return true
	}
	return false
}

var (
	kernelRelease = regexp.MustCompile(`^(\d{1,5})\.(\d{1,5})(?:\D|$)`)
	kernelFloor   = regexp.MustCompile(`^(\d{1,5})\.(\d{1,5})$`)
)

// ValidKernelFloor reports whether floor is a "major.minor" release, the form
// a kernel floor is declared in.
func ValidKernelFloor(floor string) bool { return kernelFloor.MatchString(floor) }

// KernelBelow compares a node's kernel, as uname -r printed it, with a
// "major.minor" floor. Only the first two numbers decide which kernel
// features exist, so that is all it reads. known is false when either side
// does not parse: a caller then has no fact to act on.
func KernelBelow(kernel, floor string) (below, known bool) {
	k := kernelRelease.FindStringSubmatch(kernel)
	f := kernelFloor.FindStringSubmatch(floor)
	if k == nil || f == nil {
		return false, false
	}
	kMajor, _ := strconv.Atoi(k[1])
	kMinor, _ := strconv.Atoi(k[2])
	fMajor, _ := strconv.Atoi(f[1])
	fMinor, _ := strconv.Atoi(f[2])
	if kMajor != fMajor {
		return kMajor < fMajor, true
	}
	return kMinor < fMinor, true
}
