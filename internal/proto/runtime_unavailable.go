package proto

import "slices"

// Why the container runtime an agent was told to use (--driver) is not
// running, reported in SysInfo.RuntimeGPUBlocked while the agent has no
// runtime at all (ADR 0097). The field's meaning is "this node's runtime
// cannot run instances"; these are the codes for a runtime that never came
// up, beside the accelerator.RuntimeGPUBlocked* codes for one that runs but
// cannot hand a container the cards. An agent that was told to use none
// (--driver=none), or whose auto-detection found none, reports neither.
const (
	// RuntimeUnavailableUnreachable: the runtime's control endpoint did not
	// answer, or answered that it is unavailable (a Kubernetes node's API
	// server could not be reached, or returned 5xx or 429). The agent keeps
	// asking and restarts itself once it answers.
	RuntimeUnavailableUnreachable = "runtime_unreachable"
	// RuntimeUnavailableSetupFailed: the runtime answered and refused, or the
	// node does not meet what it needs (the API server answered with another
	// error such as 403, the pod's environment is incomplete, the kubelet does not
	// run containerd, the host tools could not be prepared), or the driver
	// named does not exist or cannot run on this OS.
	RuntimeUnavailableSetupFailed = "runtime_setup_failed"
)

// RuntimeUnavailableCodes is every RuntimeUnavailable* code, the one list
// of them: a query for nodes without a runtime and RuntimeUnavailable both
// read it.
func RuntimeUnavailableCodes() []string {
	return []string{RuntimeUnavailableUnreachable, RuntimeUnavailableSetupFailed}
}

// RuntimeUnavailable reports whether code says the node has no runtime at
// all (RuntimeUnavailable*), rather than one that cannot use the cards.
func RuntimeUnavailable(code string) bool {
	return slices.Contains(RuntimeUnavailableCodes(), code)
}
