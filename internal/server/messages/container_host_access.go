package messages

// Container host access codes (ADR 0129): a deployment's own container
// options that take host access are refused while the platform security
// setting container_host_access is off. Their warning siblings,
// WarningDockerArgHostAccess and WarningMountHostPathHostAccess, are in
// warning.go.
const (
	// ErrorDockerArgHostAccessRefused reports a docker arg of the closed set
	// in ADR 0129 decision 2 (--privileged, a host namespace, a capability
	// beyond docker's defaults, a loosened security profile, a host device,
	// ...). Params: arg (the token as written), option.
	ErrorDockerArgHostAccessRefused = "DOCKER_ARG_HOST_ACCESS_REFUSED"
	// ErrorMountHostPathHostAccessRefused reports an extra mount whose host
	// path equals, lies inside or is a parent of a protected host directory
	// (ADR 0129 decision 3). Params: host_path (as written), protected.
	ErrorMountHostPathHostAccessRefused = "MOUNT_HOST_PATH_HOST_ACCESS_REFUSED"
)
