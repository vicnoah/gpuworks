// Package selfinstalltest is a systemd host for the installer's tests: a
// unit directory that systemctl and the coreutils file commands the
// installer runs act on as they would on a real host. It does not import
// selfinstall, so selfinstall's own tests use it as well as the tests that
// drive the installer from outside.
//
// The answers it gives for a drop-in directory without its unit
// (CheckDropInOnlyAnswers) are checked against a real systemd by
// TestUninstallProductDropInsOnRealSystemd in internal/server/cli; where
// the two disagree, real systemd is right and this model is fixed.
package selfinstalltest

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// Host is a systemd host's unit directory and its manager's view of one
// unit. systemd's view changes only at daemon-reload, as a real manager's
// does: a unit file deleted without a reload is still loaded. A reload
// after the file of a running unit is deleted leaves it not-found but still
// active, and stop still stops it (checked on systemd 255.4).
type Host struct {
	mu sync.Mutex
	// UnitDir is where unit files live (/etc/systemd/system).
	UnitDir string
	// Unit is the unit's name without ".service".
	Unit string
	// Roots are the directories file commands may touch; UnitDir is always
	// one. A file command outside them fails, so a test cannot reach the
	// real /etc.
	Roots []string
	// Fail fails a command, keyed by its line without "sudo" ("systemctl
	// daemon-reload", "rm -f /path"), before it changes anything.
	Fail map[string]error

	loaded, active, enabled bool
}

// NewHost is a host whose manager has loaded, enabled and started the unit
// when its file is in unitDir, and knows nothing of it otherwise.
func NewHost(unitDir, unit string, roots ...string) *Host {
	h := &Host{UnitDir: unitDir, Unit: unit, Roots: append([]string{unitDir}, roots...), Fail: map[string]error{}}
	if _, err := os.Lstat(h.unitPath()); err == nil {
		h.loaded, h.active, h.enabled = true, true, true
	}
	return h
}

func (h *Host) unitPath() string { return filepath.Join(h.UnitDir, h.Unit+".service") }

// Exec runs path with args and stdin as root on the host and returns its
// stdout. handled is false for a program the host does not model, which the
// caller answers itself. Every systemctl command is handled: one this model
// does not know fails, it never succeeds by default.
func (h *Host) Exec(path string, args []string, stdin io.Reader) (out string, handled bool, err error) {
	switch path {
	case "systemctl", "mkdir", "tee", "chmod", "rm", "rmdir":
	default:
		return "", false, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	line := strings.Join(append([]string{path}, args...), " ")
	if err := h.Fail[line]; err != nil {
		return "", true, err
	}
	if path == "systemctl" {
		out, err := h.systemctl(args)
		return out, true, err
	}
	return "", true, h.file(path, args, stdin)
}

// systemctl answers as systemd 255 does for the unit.
func (h *Host) systemctl(args []string) (string, error) {
	if len(args) == 1 && args[0] == "daemon-reload" {
		_, err := os.Lstat(h.unitPath())
		h.loaded = err == nil
		if !h.loaded {
			h.enabled = false
		}
		return "", nil
	}
	if len(args) < 2 {
		return "", fmt.Errorf("systemctl %s: not modelled", strings.Join(args, " "))
	}
	verb, unit := args[0], args[len(args)-1]
	if unit != h.Unit && unit != h.Unit+".service" {
		return "", fmt.Errorf("systemctl %s: unit %s is not modelled", strings.Join(args, " "), unit)
	}
	_, fileErr := os.Lstat(h.unitPath())
	switch {
	case verb == "show":
		return h.show(args[1 : len(args)-1])
	case verb == "is-active" && (len(args) == 2 || (len(args) == 3 && args[1] == "--quiet")):
		if !h.active {
			return "", errors.New("exit status 3")
		}
		return "", nil
	case len(args) != 2:
	case verb == "stop":
		if !h.loaded && !h.active {
			return "", fmt.Errorf("Failed to stop %s.service: Unit %s.service not loaded.", h.Unit, h.Unit)
		}
		h.active = false
		return "", nil
	case verb == "start" || verb == "restart":
		if !h.loaded {
			return "", fmt.Errorf("Failed to %s %s.service: Unit %s.service not found.", verb, h.Unit, h.Unit)
		}
		h.active = true
		return "", nil
	case verb == "disable" || verb == "enable":
		if errors.Is(fileErr, os.ErrNotExist) {
			return "", fmt.Errorf("Failed to %s unit: Unit file %s.service does not exist.", verb, h.Unit)
		}
		h.enabled = verb == "enable"
		return "", nil
	}
	return "", fmt.Errorf("systemctl %s: not modelled", strings.Join(args, " "))
}

// show answers the properties asked for, one per line, as `systemctl show`
// prints them.
func (h *Host) show(flags []string) (string, error) {
	var props []string
	for n := 0; n < len(flags); n++ {
		switch f := flags[n]; {
		case f == "--no-pager":
		case f == "-p" && n+1 < len(flags):
			n++
			props = append(props, strings.Split(flags[n], ",")...)
		case strings.HasPrefix(f, "--property="):
			props = append(props, strings.Split(strings.TrimPrefix(f, "--property="), ",")...)
		default:
			return "", fmt.Errorf("systemctl show %s: not modelled", f)
		}
	}
	if len(props) == 0 {
		return "", errors.New("systemctl show without -p: not modelled")
	}
	var b strings.Builder
	for _, p := range props {
		value := ""
		switch p {
		case "LoadState":
			value = "not-found"
			if h.loaded {
				value = "loaded"
			}
		case "ActiveState":
			value = "inactive"
			if h.active {
				value = "active"
			}
		case "UnitFileState":
			if h.loaded {
				value = "disabled"
				if h.enabled {
					value = "enabled"
				}
			}
		default:
			return "", fmt.Errorf("systemctl show -p %s: not modelled", p)
		}
		fmt.Fprintf(&b, "%s=%s\n", p, value)
	}
	return b.String(), nil
}

// file carries out a coreutils command as it would on the host.
func (h *Host) file(path string, args []string, stdin io.Reader) error {
	args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--" })
	line := path + " " + strings.Join(args, " ")
	for _, a := range args {
		if strings.HasPrefix(a, "/") && !h.within(a) {
			return fmt.Errorf("%s touches %s outside the test host", line, a)
		}
	}
	switch {
	case path == "mkdir" && len(args) == 2 && args[0] == "-p":
		return os.MkdirAll(args[1], 0o755)
	case path == "tee" && len(args) == 1 && stdin != nil:
		body, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		return os.WriteFile(args[0], body, 0o644)
	case path == "chmod" && len(args) == 2:
		var mode os.FileMode
		if _, err := fmt.Sscanf(args[0], "%o", &mode); err != nil {
			return fmt.Errorf("%s: %w", line, err)
		}
		return os.Chmod(args[1], mode)
	case path == "rm" && len(args) >= 2 && args[0] == "-f":
		for _, p := range args[1:] {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	case path == "rmdir" && len(args) == 1:
		// Like rmdir(1), a directory that is not empty stays and fails.
		return os.Remove(args[0])
	}
	return fmt.Errorf("%s: not modelled", line)
}

func (h *Host) within(path string) bool {
	for _, root := range h.Roots {
		rel, err := filepath.Rel(root, path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			return true
		}
	}
	return false
}

// Systemctl runs systemctl with args as root and returns its stdout.
type Systemctl func(args ...string) (string, error)

// HostSystemctl is h's systemctl.
func (h *Host) HostSystemctl() Systemctl {
	return func(args ...string) (string, error) {
		out, _, err := h.Exec("systemctl", args, nil)
		return out, err
	}
}

// CheckDropInOnlyAnswers checks how systemctl answers for unit when only
// its drop-in directory is in unitDir, holding one drop-in: after
// daemon-reload LoadState is not-found (the directory alone does not load
// the unit, which an interrupted uninstall's retry relies on) and disable
// fails. It removes the directory and reloads again before returning. The
// fixture's test and the real-systemd test both run it, so the fixture's
// answers are the real ones. The unit must not exist.
func CheckDropInOnlyAnswers(t testing.TB, unitDir, unit string, systemctl Systemctl) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(unitDir, unit+".service")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s.service exists in %s: %v", unit, unitDir, err)
	}
	dir := filepath.Join(unitDir, unit+".service.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
		if _, err := systemctl("daemon-reload"); err != nil {
			t.Error(err)
		}
	}()
	if err := os.WriteFile(filepath.Join(dir, "host-identity.conf"), []byte("[Service]\nExecStartPre=-+/usr/bin/true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := systemctl("daemon-reload"); err != nil {
		t.Fatalf("daemon-reload: %v", err)
	}
	out, err := systemctl("show", "-p", "LoadState", unit)
	if err != nil || strings.TrimSpace(out) != "LoadState=not-found" {
		t.Fatalf("show -p LoadState %s with only its drop-in directory = %q, %v; want LoadState=not-found", unit, out, err)
	}
	if _, err := systemctl("disable", unit); err == nil {
		t.Fatalf("disable %s without its unit file succeeded", unit)
	}
}
