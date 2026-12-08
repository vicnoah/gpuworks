package provision

import (
	"context"
	"errors"
	"strings"

	"golang.org/x/crypto/ssh"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// configureProviderDNS applies the provider's documented accelerated resolver
// before the agent starts. The generic one-click installer does not otherwise
// know which cloud network it is running in, so callers must identify the
// provider explicitly. This is best-effort because some images mount an
// immutable resolv.conf; agent installation should still be usable there.
func configureProviderDNS(ctx context.Context, client *ssh.Client, providerKind, region string, useSudo bool, password string) (CheckResult, bool) {
	if !strings.EqualFold(strings.TrimSpace(providerKind), "compshare") || !compshareAcceleratedRegion(region) {
		return CheckResult{}, false
	}
	const content = "nameserver 100.90.90.90\\nnameserver 100.90.90.100\\n"
	command := "printf '" + content + "' >/etc/resolv.conf && echo " + providerDNSDone
	if useSudo {
		command = sudoProgram + " -n sh -c " + shellQuote(command)
	}
	out, err := run(ctx, client, command)
	if err != nil && !useSudo && strings.TrimSpace(password) != "" {
		// Cloud images often provide password-based sudo without enabling
		// passwordless sudo. The SSH password is already supplied by the caller;
		// feed it only to sudo's stdin and never include it in diagnostics.
		out, err = runWithInput(ctx, client, sudoProgram+" -S -p '' sh -c "+shellQuote(command), password)
	}
	params := map[string]any{"provider": "compshare"}
	notSet := func(evidence string) CheckResult {
		return WarnCheck(CheckIDProviderDNS, messages.CheckProviderDNSNotSet, "the provider's accelerated DNS resolvers could not be set", params).WithEvidence(evidence)
	}
	if err != nil {
		return notSet(outputEvidence(out, err)), true
	}
	resolv, verifyErr := run(ctx, client, "cat /etc/resolv.conf")
	if verifyErr != nil {
		return notSet(outputEvidence(out, verifyErr)), true
	}
	if !strings.Contains(resolv, "100.90.90.90") {
		if !hasLine(out, providerDNSDone) {
			// Exit 0 without the closing line: the command did not run as
			// given (a sudo wrapper that empties quoted arguments runs an
			// empty script) and wrote nothing.
			return notSet(outputEvidence(out, errProviderDNSUnconfirmed)), true
		}
		return notSet(resolv), true
	}
	return PassCheck(CheckIDProviderDNS, messages.CheckProviderDNSSet, "the provider's accelerated DNS resolvers are set", params).WithEvidence(resolv), true
}

// sudoProgram is the sudo the remote commands that hand sudo a quoted script
// run, by absolute path: the sudo first on PATH can be a wrapper script, such
// as gcc-toolset's on EL8, that empties every argument containing a single
// quote and so runs an empty script, which exits 0 having done nothing. A
// host whose only sudo is elsewhere (needsSudo looks on PATH) gets the
// step's best-effort warning instead.
const sudoProgram = "/usr/bin/sudo"

// providerDNSDone is the line the resolver command prints once it has written
// resolv.conf.
const providerDNSDone = "gpuworks-provider-dns-set"

var errProviderDNSUnconfirmed = errors.New("the resolver command exited without its closing line: it did not run as given")

// hasLine reports whether out has line as one of its lines.
func hasLine(out, line string) bool {
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) == line {
			return true
		}
	}
	return false
}

func compshareAcceleratedRegion(region string) bool {
	s := strings.ToLower(strings.TrimSpace(region))
	s = strings.ReplaceAll(s, " ", "")
	for _, marker := range []string{
		"华北一c", "上海二a", "上海二b", "华北二a", "华北二c",
		"cn-wlcb", "cn-sh2-a", "cn-sh2-b", "cn-bj2-a", "cn-bj2-c",
	} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}
