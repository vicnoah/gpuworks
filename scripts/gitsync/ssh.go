package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
)

// GitLab is reached over SSH where its HTTP front end refuses large request
// bodies: a push of more than its body limit (nginx's 1 MiB default) fails
// with HTTP 413 however git splits it, while SSH carries the pack as a
// stream.

func isSSHURL(raw string) bool {
	return strings.HasPrefix(raw, "ssh://")
}

// checkRemoteURL accepts an http(s) URL without credentials, or an ssh:// URL
// whose only user info is the login name (git@); secrets come from the
// environment, never from the URL.
func checkRemoteURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%q: %v", redact(raw), err)
	}
	if u.User == nil {
		return nil
	}
	if _, hasPassword := u.User.Password(); u.Scheme == "ssh" && !hasPassword {
		return nil
	}
	return fmt.Errorf("%q: give the URL without credentials; tokens come from the environment", redact(raw))
}

// sshCommand is the GIT_SSH_COMMAND that logs in with one key and trusts only
// the pinned host keys: the service has no agent, no ~/.ssh and no one to
// answer a prompt, so anything else must fail instead of waiting.
func sshCommand(key, knownHosts string) (string, error) {
	if key == "" || knownHosts == "" {
		return "", errors.New("an ssh:// URL needs the key file and the known-hosts file")
	}
	for _, path := range []string{key, knownHosts} {
		if _, err := os.Stat(path); err != nil {
			return "", err
		}
	}
	return strings.Join([]string{
		"ssh", "-F", "/dev/null",
		"-i", shellQuote(key),
		"-o", "IdentitiesOnly=yes",
		"-o", "UserKnownHostsFile=" + shellQuote(knownHosts),
		"-o", "StrictHostKeyChecking=yes",
		// The known-hosts file is read-only to the service: do not try to
		// record the host's address next to its name.
		"-o", "CheckHostIP=no",
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=30",
	}, " "), nil
}

// shellQuote quotes a path for GIT_SSH_COMMAND, which git runs through sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
