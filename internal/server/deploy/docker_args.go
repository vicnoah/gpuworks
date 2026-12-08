package deploy

import (
	"strings"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// Docker argument codes answer a deployment's own docker args that restate
// something the launch already owns. Such an argument is never silently
// dropped or overridden at run time: the request is refused and names the
// field (or platform concern) that holds the value instead.
const (
	// ErrorDockerArgPlatformManaged reports an option the platform sets on
	// every container: its name and lifecycle, its network and published
	// ports, and the accelerators the scheduler assigned.
	ErrorDockerArgPlatformManaged = "DOCKER_ARG_PLATFORM_MANAGED"
	// ErrorDockerArgUseShmField reports --shm-size, which the deployment's
	// shared memory field states.
	ErrorDockerArgUseShmField = "DOCKER_ARG_USE_SHM_FIELD"
	// ErrorDockerArgUseEnvField reports -e/--env/--env-file, which the
	// deployment's environment rows state.
	ErrorDockerArgUseEnvField = "DOCKER_ARG_USE_ENV_FIELD"
	// ErrorDockerArgUseMountField reports -v/--volume/--mount, which the
	// deployment's mount rows state.
	ErrorDockerArgUseMountField = "DOCKER_ARG_USE_MOUNT_FIELD"
	// ErrorDockerArgUseEntrypointField reports --entrypoint, which the
	// deployment's entrypoint override states.
	ErrorDockerArgUseEntrypointField = "DOCKER_ARG_USE_ENTRYPOINT_FIELD"
	// ErrorDockerArgUseResourceField reports a CPU or memory limit (--cpus,
	// --cpu-quota, --cpu-period, -m/--memory, --memory-swap,
	// --memory-reservation), which the deployment's and the template spec's
	// container limit fields state (ADR 0121).
	ErrorDockerArgUseResourceField = "DOCKER_ARG_USE_RESOURCE_FIELD"
	// ErrorShmSizeWithHostIPC reports a shared memory size together with
	// --ipc=host: the container then uses the host's /dev/shm and the size
	// would have no effect.
	ErrorShmSizeWithHostIPC = "SHM_SIZE_WITH_HOST_IPC"
)

// managedDockerOptions maps each docker run option a deployment may not state
// to the code that says where its value lives. Aliases are listed under every
// spelling docker accepts.
var managedDockerOptions = map[string]string{
	"--name":        ErrorDockerArgPlatformManaged,
	"--detach":      ErrorDockerArgPlatformManaged,
	"--attach":      ErrorDockerArgPlatformManaged,
	"--rm":          ErrorDockerArgPlatformManaged,
	"--restart":     ErrorDockerArgPlatformManaged,
	"--network":     ErrorDockerArgPlatformManaged,
	"--net":         ErrorDockerArgPlatformManaged,
	"--publish":     ErrorDockerArgPlatformManaged,
	"--publish-all": ErrorDockerArgPlatformManaged,
	"--gpus":        ErrorDockerArgPlatformManaged,
	"--runtime":     ErrorDockerArgPlatformManaged,
	"--shm-size":    ErrorDockerArgUseShmField,
	"--env":         ErrorDockerArgUseEnvField,
	"--env-file":    ErrorDockerArgUseEnvField,
	"--volume":      ErrorDockerArgUseMountField,
	"--mount":       ErrorDockerArgUseMountField,
	"--entrypoint":  ErrorDockerArgUseEntrypointField,
	// Pinning (--cpuset-cpus) is placement, not a limit, and stays allowed.
	"--cpus":               ErrorDockerArgUseResourceField,
	"--cpu-quota":          ErrorDockerArgUseResourceField,
	"--cpu-period":         ErrorDockerArgUseResourceField,
	"--memory":             ErrorDockerArgUseResourceField,
	"--memory-swap":        ErrorDockerArgUseResourceField,
	"--memory-reservation": ErrorDockerArgUseResourceField,
}

// managedDockerShortOptions are the single-letter spellings of the managed
// options above, and shortValueOptions the docker run letters that take a
// value, after which the rest of a combined short token is that value.
var (
	managedDockerShortOptions = map[byte]string{'d': "--detach", 'a': "--attach", 'p': "--publish", 'P': "--publish-all", 'e': "--env", 'v': "--volume", 'm': "--memory"}
	shortValueOptions         = "acehlmpuvw"
)

// ValidateDockerArgs judges one layer's docker args together with that same
// layer's own shared memory size: a deployment's own container_overrides, and
// a template spec's docker_args with its shm_bytes (inferencecatalog), call
// this one function so an option refused in one layer is refused in the
// other. It answers the first of DockerArgErrors. Only the layer's own args
// are judged: arguments the launch adds itself (the compute network's RDMA
// options) are the platform's, not a restatement of them.
//
// Options that hand the container the host (--privileged, --pid, ...) are
// not judged here: whether they are refused depends on who wrote the layer
// and on the platform security setting (ADR 0129), so DockerArgHostAccess
// lists them and the deployment layer decides.
func ValidateDockerArgs(args []string, shmBytes int64) error {
	if errs := DockerArgErrors(args, shmBytes); len(errs) > 0 {
		return errs[0]
	}
	return nil
}

// DockerArgErrors answers every docker arg ValidateDockerArgs refuses, in
// argument order, so a form shows all of them at once instead of one per
// correction.
func DockerArgErrors(args []string, shmBytes int64) []error {
	var errs []error
	for index, arg := range args {
		token := strings.TrimSpace(arg)
		option := dockerOptionName(token)
		if option == "" {
			continue
		}
		if code, managed := managedDockerOptions[option]; managed {
			errs = append(errs, messages.NewProductError(code, "docker arg "+token+" restates "+option+", which the deployment does not take from docker args", map[string]any{"arg": token, "option": option}))
			continue
		}
		if option == "--ipc" && shmBytes > 0 && dockerOptionValue(args, index) == "host" {
			errs = append(errs, messages.NewProductError(ErrorShmSizeWithHostIPC, "a shared memory size has no effect with --ipc=host", map[string]any{"arg": token}))
		}
	}
	return errs
}

// DockerArgsStateResourceLimits reports whether args state a CPU or memory
// limit option. A launch resolved before limits became typed fields carried
// them this way, and its record still does.
func DockerArgsStateResourceLimits(args []string) bool {
	for _, arg := range args {
		if managedDockerOptions[dockerOptionName(strings.TrimSpace(arg))] == ErrorDockerArgUseResourceField {
			return true
		}
	}
	return false
}

// DockerArgsShareHostIPC answers whether docker args put the container in the
// host's IPC namespace, where /dev/shm is the host's own and no size applies.
func DockerArgsShareHostIPC(args []string) bool {
	for index, arg := range args {
		if dockerOptionName(strings.TrimSpace(arg)) == "--ipc" && dockerOptionValue(args, index) == "host" {
			return true
		}
	}
	return false
}

// shmSizeWithTemplateHostIPC reports the cross-layer form of
// ErrorShmSizeWithHostIPC: the deployment's own shm_bytes has no effect
// because the selected template's docker_args already put the container on
// the host's IPC namespace. The deployment did not state --ipc=host itself,
// so ValidateDockerArgs (which only sees the deployment's own args)
// cannot catch this; it is checked once the template layer is known, beside
// launchShmBytes.
func shmSizeWithTemplateHostIPC() error {
	return messages.NewProductError(ErrorShmSizeWithHostIPC,
		"a shared memory size has no effect with --ipc=host, which the template sets",
		map[string]any{"arg": "--ipc=host"})
}

// dockerOptionName answers the long option a docker args token names, or ""
// for a value token. A token may carry its value after "=" or, as the deploy
// form's one-row-per-argument editor allows, after a space.
func dockerOptionName(token string) string {
	if strings.HasPrefix(token, "--") {
		name, _, _ := strings.Cut(token, "=")
		name, _, _ = strings.Cut(name, " ")
		return name
	}
	if !strings.HasPrefix(token, "-") || len(token) < 2 {
		return ""
	}
	// A combined short token such as -it or -dp8000:8000: every letter up to
	// the first value-taking one is its own flag.
	for i := 1; i < len(token); i++ {
		letter := token[i]
		if option, managed := managedDockerShortOptions[letter]; managed {
			return option
		}
		if strings.IndexByte(shortValueOptions, letter) >= 0 {
			break
		}
	}
	return ""
}

// splitDockerArgRows turns each "option value" row the deploy form's editor
// allows into the two arguments docker run reads, so the launch runs what the
// checks above judged: they trim a row, so an option's row loses the spaces
// around it here. A space after "=" belongs to the value, and a row that
// names no option is passed as written. Nothing is unquoted.
func splitDockerArgRows(args []string) []string {
	var out []string // nil for no args, as the launch had before
	for _, arg := range args {
		token := strings.TrimSpace(arg)
		at := strings.IndexAny(token, " =")
		switch {
		case !strings.HasPrefix(token, "-"):
			out = append(out, arg)
			continue
		case at < 0 || token[at] == '=':
			out = append(out, token)
			continue
		}
		out = append(out, token[:at], strings.TrimSpace(token[at+1:]))
	}
	return out
}

// dockerOptionValue answers the value of the option at args[index], in any of
// the forms dockerOptionName accepts.
func dockerOptionValue(args []string, index int) string {
	token := strings.TrimSpace(args[index])
	if _, value, ok := strings.Cut(token, "="); ok {
		return strings.TrimSpace(value)
	}
	if _, value, ok := strings.Cut(token, " "); ok {
		return strings.TrimSpace(value)
	}
	if index+1 < len(args) {
		return strings.TrimSpace(args[index+1])
	}
	return ""
}
