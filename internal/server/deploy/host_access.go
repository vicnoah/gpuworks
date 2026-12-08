package deploy

import (
	"path"
	"slices"
	"strings"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// HostAccess is one item of a deployment's own container options that takes
// host access or bypasses the container's isolation (ADR 0129): a docker arg
// of the closed set in decision 2, or an extra mount of a protected host
// directory (decision 3). Whether it is refused is not decided here: that
// takes the platform setting and, on an edit, the stored deployment
// (deployment.Service.ContainerHostAccess).
type HostAccess struct {
	// Index is the docker arg's index in docker_args, or the mount row's in
	// extra_mounts.
	Index int
	// Arg and Option name a docker arg item: the token as written and the
	// option it states.
	Arg    string
	Option string
	// HostPath and Protected name a mount item: the row's host path as
	// written and the protected directory it hits.
	HostPath  string
	Protected string
	key       string
}

// Key is the item's meaning: the option and its normalized value, or the
// mount's cleaned host path. Two spellings of the same thing have one key.
func (h HostAccess) Key() string { return h.key }

// Refusal is the coded error that refuses the item.
func (h HostAccess) Refusal() error {
	if h.HostPath != "" {
		return messages.NewProductError(messages.ErrorMountHostPathHostAccessRefused,
			"mount host path "+h.HostPath+" gives the container the host's "+h.Protected+"; a platform administrator can allow host access in the security settings",
			map[string]any{"host_path": h.HostPath, "protected": h.Protected})
	}
	return messages.NewProductError(messages.ErrorDockerArgHostAccessRefused,
		"docker arg "+h.Arg+" gives the container host access ("+h.Option+"); a platform administrator can allow host access in the security settings",
		map[string]any{"arg": h.Arg, "option": h.Option})
}

// Warning is the warning that names the item where it is accepted.
func (h HostAccess) Warning() messages.Warning {
	if h.HostPath != "" {
		return messages.NewWarning(messages.WarningMountHostPathHostAccess, map[string]any{"host_path": h.HostPath, "protected": h.Protected})
	}
	return messages.NewWarning(messages.WarningDockerArgHostAccess, map[string]any{"arg": h.Arg, "option": h.Option})
}

// HostAccess lists the overrides' host access items: the docker args', then
// the mounts'.
func (o ContainerOverrides) HostAccess() []HostAccess {
	return append(DockerArgHostAccess(o.DockerArgs), MountHostAccess(o.ExtraMounts)...)
}

// HostAccessWarnings names each item as accepted.
func HostAccessWarnings(items []HostAccess) []messages.Warning {
	var warnings []messages.Warning
	for _, item := range items {
		warnings = append(warnings, item.Warning())
	}
	return warnings
}

// defaultCapabilities is docker's default capability set, which is what the
// Pod Security Standards Baseline allows a container to add.
var defaultCapabilities = []string{
	"AUDIT_WRITE", "CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID", "KILL", "MKNOD",
	"NET_BIND_SERVICE", "SETFCAP", "SETGID", "SETPCAP", "SETUID", "SYS_CHROOT",
}

// safeSysctls are the sysctls the Baseline allows.
var safeSysctls = []string{
	"kernel.shm_rmid_forced", "net.ipv4.ip_local_port_range", "net.ipv4.ip_unprivileged_port_start",
	"net.ipv4.tcp_syncookies", "net.ipv4.ping_group_range", "net.ipv4.ip_local_reserved_ports",
	"net.ipv4.tcp_keepalive_time", "net.ipv4.tcp_fin_timeout", "net.ipv4.tcp_keepalive_intvl",
	"net.ipv4.tcp_keepalive_probes",
}

// hostAccessValue answers whether the option at args[index], whose value is
// value, takes host access, and the normalized value its key carries. Every
// option of ADR 0129 decision 2 has a case, docker's and the ones only
// nerdctl has (--pidfile, --rootfs, --init-binary, a binary:// log driver,
// a json-file log-path); any other option is not host access.
func hostAccessValue(option, value string) (string, bool) {
	switch option {
	case "--privileged", "--rootfs":
		return "", !strings.EqualFold(value, "false")
	case "--pid":
		return strings.ToLower(value), value != ""
	case "--ipc":
		lower := strings.ToLower(value)
		return lower, lower == "host" || strings.HasPrefix(lower, "container:")
	case "--uts", "--userns", "--cgroupns":
		lower := strings.ToLower(value)
		return lower, lower == "host"
	case "--cap-add":
		var refused []string
		for _, capability := range strings.Split(value, ",") {
			name := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(capability)), "CAP_")
			if name != "" && !slices.Contains(defaultCapabilities, name) {
				refused = append(refused, name)
			}
		}
		slices.Sort(refused)
		return strings.Join(refused, ","), len(refused) > 0
	case "--security-opt":
		normalized := strings.ToLower(value)
		if !strings.Contains(normalized, "=") {
			normalized = strings.Replace(normalized, ":", "=", 1)
		}
		return normalized, normalized != "no-new-privileges" && normalized != "no-new-privileges=true"
	case "--sysctl":
		name, _, _ := strings.Cut(value, "=")
		return value, !slices.Contains(safeSysctls, strings.TrimSpace(name))
	case "--log-driver":
		lower := strings.ToLower(value)
		return lower, strings.HasPrefix(lower, "binary://")
	case "--log-opt":
		key, _, _ := strings.Cut(value, "=")
		return value, strings.EqualFold(strings.TrimSpace(key), "log-path")
	case "--device", "--device-cgroup-rule", "--volumes-from", "--cgroup-parent", "--cidfile", "--label-file",
		"--pidfile", "--init-binary":
		return value, value != ""
	}
	return "", false
}

// DockerArgHostAccess lists the docker args of the closed set in ADR 0129
// decision 2, in argument order. A value may follow "=", a space in the same
// row, or be the next argument; --privileged and --rootfs are flags and only
// read a value written in their own token.
func DockerArgHostAccess(args []string) []HostAccess {
	var items []HostAccess
	for index, arg := range args {
		token := strings.TrimSpace(arg)
		option := dockerOptionName(token)
		if option == "" {
			continue
		}
		value, inline := writtenOptionValue(token)
		if !inline && option != "--privileged" && option != "--rootfs" && index+1 < len(args) {
			value = strings.TrimSpace(args[index+1])
		}
		normalized, hostAccess := hostAccessValue(option, value)
		if !hostAccess {
			continue
		}
		items = append(items, HostAccess{Index: index, Arg: token, Option: option, key: option + "=" + normalized})
	}
	return items
}

// writtenOptionValue answers the value a token carries itself: everything
// after the first "=" or space that follows the option name, so a row such as
// "--security-opt no-new-privileges=true" reads as docker would read the two
// arguments it is split into (splitDockerArgRows).
func writtenOptionValue(token string) (string, bool) {
	at := strings.IndexAny(token, " =")
	if at < 0 {
		return "", false
	}
	return strings.TrimSpace(token[at+1:]), true
}

// protectedHostDirectories are the host directories of ADR 0129 decision 3.
// A parent of several answers the first listed.
var protectedHostDirectories = []string{
	"/etc", "/root", "/boot", "/proc", "/sys", "/dev", "/run", "/var/lib", "/var/run",
	"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/opt/gpuworks",
}

// agentModelsDirectory is the default model directory inside the agent's
// state directory: mounting it is not host access.
const agentModelsDirectory = "/opt/gpuworks/models"

// MountHostAccess lists the mount rows whose host path, cleaned as written
// (symlinks on the node are not resolved), equals, lies inside or is a parent
// of a protected directory.
func MountHostAccess(mounts []ContainerMount) []HostAccess {
	var items []HostAccess
	for index, mount := range mounts {
		written := strings.TrimSpace(mount.HostPath)
		if !strings.HasPrefix(written, "/") {
			continue
		}
		if protected := protectedDirectoryOf(path.Clean(written)); protected != "" {
			items = append(items, HostAccess{Index: index, HostPath: mount.HostPath, Protected: protected, key: "mount:" + path.Clean(written)})
		}
	}
	return items
}

func protectedDirectoryOf(clean string) string {
	if clean == agentModelsDirectory || strings.HasPrefix(clean, agentModelsDirectory+"/") {
		return ""
	}
	for _, protected := range protectedHostDirectories {
		if clean == protected || strings.HasPrefix(clean, protected+"/") || strings.HasPrefix(protected, strings.TrimSuffix(clean, "/")+"/") {
			return protected
		}
	}
	return ""
}
