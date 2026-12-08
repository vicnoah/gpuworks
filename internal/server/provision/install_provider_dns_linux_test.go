//go:build linux

package provision

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/sudowrappertest"
)

// providerDNSHost is an SSH host whose login has gcc-toolset's sudo wrapper
// first on PATH (package sudowrappertest). Its commands run through a real
// shell with two seams: the host's /etc/resolv.conf is a file of the test's,
// and its /usr/bin/sudo is the fixture's real sudo, or, with pathSudo, the
// sudo PATH finds, which is how the step ran before GWKS-816.
type providerDNSHost struct {
	sudowrappertest.Host
	resolv   string
	client   *ssh.Client
	mu       sync.Mutex
	commands []string
}

func newProviderDNSHost(t *testing.T, pathSudo bool) *providerDNSHost {
	t.Helper()
	h := &providerDNSHost{Host: sudowrappertest.Install(t), resolv: filepath.Join(t.TempDir(), "resolv.conf")}
	if err := os.WriteFile(h.resolv, []byte("nameserver 127.0.0.53\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sudo := h.Real
	if pathSudo {
		sudo = "sudo"
	}
	handler := func(cmd string, _ io.Reader) (string, string, uint32) {
		h.mu.Lock()
		h.commands = append(h.commands, cmd)
		h.mu.Unlock()
		cmd = strings.ReplaceAll(cmd, "/etc/resolv.conf", h.resolv)
		cmd = strings.ReplaceAll(cmd, sudoProgram+" ", sudo+" ")
		c := exec.Command("sh", "-c", cmd)
		var stdout, stderr strings.Builder
		c.Stdout, c.Stderr = &stdout, &stderr
		status := uint32(0)
		if err := c.Run(); err != nil {
			status = 1
		}
		return stdout.String(), stderr.String(), status
	}
	host, port := startFakeSSHServer(t, "ops", "pw", handler)
	h.client = dialFakeSSH(t, host, port, "ops", "pw")
	return h
}

func (h *providerDNSHost) sent() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.commands...)
}

func (h *providerDNSHost) resolvConf(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(h.resolv)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// The resolver step hands sudo a script with single quotes. Through
// /usr/bin/sudo the wrapper on PATH never runs and the resolvers are set.
func TestProviderDNSRunsThroughUsrBinSudoPastAWrapperOnPath(t *testing.T) {
	h := newProviderDNSHost(t, false)
	check, ok := configureProviderDNS(context.Background(), h.client, "compshare", "cn-wlcb", true, "")
	if !ok || check.Status != proto.CheckPass || check.Code != messages.CheckProviderDNSSet {
		t.Fatalf("check = %+v", check)
	}
	if got := h.resolvConf(t); got != "nameserver 100.90.90.90\nnameserver 100.90.90.100\n" {
		t.Fatalf("resolv.conf = %q", got)
	}
	if calls := h.Calls(t, h.WrapperLog); calls != "" {
		t.Fatalf("the wrapper on PATH ran: %q", calls)
	}
	if calls := h.Calls(t, h.RealLog); calls != "-n\n" {
		t.Fatalf("real sudo calls = %q", calls)
	}
	if sent := h.sent(); len(sent) == 0 || !strings.HasPrefix(sent[0], sudoProgram+" -n sh -c ") {
		t.Fatalf("commands = %q, want the resolver step through %s", sent, sudoProgram)
	}
}

// Through the wrapper (sudo looked up on PATH, as before GWKS-816) the script
// is emptied: the empty script exits 0 and writes nothing. The missing closing line
// turns that into the not-set warning, its evidence naming the cause.
func TestProviderDNSThroughASudoWrapperWarnsThatItDidNotRun(t *testing.T) {
	h := newProviderDNSHost(t, true)
	check, ok := configureProviderDNS(context.Background(), h.client, "compshare", "cn-wlcb", true, "")
	if !ok || check.Status != proto.CheckWarn || check.Code != messages.CheckProviderDNSNotSet {
		t.Fatalf("check = %+v", check)
	}
	if check.Evidence != errProviderDNSUnconfirmed.Error() {
		t.Fatalf("evidence = %q, want %q", check.Evidence, errProviderDNSUnconfirmed)
	}
	if got := h.resolvConf(t); got != "nameserver 127.0.0.53\n" {
		t.Fatalf("resolv.conf = %q, want it untouched", got)
	}
	if calls := h.Calls(t, h.WrapperLog); !strings.HasPrefix(calls, "-n sh -c ") {
		t.Fatalf("the wrapper did not run the step: %q", calls)
	}
}

// A root SSH user runs the step without sudo.
func TestProviderDNSAsRootRunsWithoutSudo(t *testing.T) {
	h := newProviderDNSHost(t, true)
	check, ok := configureProviderDNS(context.Background(), h.client, "compshare", "cn-wlcb", false, "")
	if !ok || check.Status != proto.CheckPass {
		t.Fatalf("check = %+v", check)
	}
	if calls := h.Calls(t, h.WrapperLog) + h.Calls(t, h.RealLog); calls != "" {
		t.Fatalf("sudo ran for a root login: %q", calls)
	}
	if sent := h.sent(); len(sent) == 0 || strings.Contains(sent[0], "sudo") {
		t.Fatalf("commands = %q", sent)
	}
}

// The password fallback (no passwordless sudo) goes through /usr/bin/sudo
// too, the password on sudo's stdin only. The direct write is refused and so
// is the one under sudo (the stand-in sudo runs as the same account), so the
// step warns; the warning never carries the password.
func TestProviderDNSPasswordFallbackUsesUsrBinSudo(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires an ordinary caller, for whom a read-only resolv.conf refuses the write")
	}
	const password = "s3cret-sudo-password"
	h := newProviderDNSHost(t, false)
	if err := os.Chmod(h.resolv, 0o444); err != nil {
		t.Fatal(err)
	}
	check, ok := configureProviderDNS(context.Background(), h.client, "compshare", "cn-wlcb", false, password)
	if !ok || check.Status != proto.CheckWarn || check.Code != messages.CheckProviderDNSNotSet {
		t.Fatalf("check = %+v", check)
	}
	if strings.Contains(check.Evidence, password) || strings.Contains(check.Message, password) {
		t.Fatalf("the warning carries the password: %+v", check)
	}
	if !strings.Contains(check.Evidence, "Permission denied") {
		t.Fatalf("evidence = %q, want the write under sudo refused", check.Evidence)
	}
	sent := h.sent()
	if len(sent) < 2 || !strings.HasPrefix(sent[1], sudoProgram+" -S -p '' sh -c ") || strings.Contains(strings.Join(sent, "\n"), password) {
		t.Fatalf("commands = %q, want the fallback through %s without the password", sent, sudoProgram)
	}
	if calls := h.Calls(t, h.RealLog); calls != "-S\n" {
		t.Fatalf("real sudo calls = %q", calls)
	}
	if calls := h.Calls(t, h.WrapperLog); calls != "" {
		t.Fatalf("the wrapper on PATH ran: %q", calls)
	}
}
