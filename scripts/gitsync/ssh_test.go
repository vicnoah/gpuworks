package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A stand-in for ssh on PATH: it records its arguments and runs the remote
// command (git-upload-pack '/path' or git-receive-pack '/path') locally, so
// the syncer fetches and pushes through git's real ssh transport.
const fakeSSH = `#!/bin/sh
printf '%s\n' "$@" >> "$FAKE_SSH_LOG"
echo --- >> "$FAKE_SSH_LOG"
for last; do :; done
exec sh -c "$last"
`

func TestGitLabOverSSHLogsInWithTheGivenKeyAndPinnedHostOnly(t *testing.T) {
	f := newFixture(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(fakeSSH), 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(t.TempDir(), "ssh.log")
	t.Setenv("FAKE_SSH_LOG", logFile)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	secrets := filepath.Join(t.TempDir(), "with space")
	if err := os.Mkdir(secrets, 0o700); err != nil {
		t.Fatal(err)
	}
	key, knownHosts := filepath.Join(secrets, "id_ed25519"), filepath.Join(secrets, "known_hosts")
	for _, path := range []string{key, knownHosts} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	command, err := sshCommand(key, knownHosts)
	if err != nil {
		t.Fatal(err)
	}
	f.s.gitlab = remote{Name: "gitlab", URL: "ssh://git@gitlab.test:9022" + f.gitlab, SSHCommand: command}

	// GitHub moved on: the cycle lists and fetches GitLab over ssh, then
	// pushes the fast-forward to it.
	head := f.commit("from github")
	f.run(f.work, "push", "--quiet", f.github, "master")
	f.cycle()
	if got := f.ref(f.gitlab, "refs/heads/master"); got != head {
		t.Fatalf("gitlab master = %q, want %s", got, head)
	}

	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	calls := strings.Split(strings.TrimSuffix(string(raw), "---\n"), "---\n")
	var sawReceivePack bool
	for _, call := range calls {
		args := strings.Split(strings.TrimSpace(call), "\n")
		joined := "\n" + strings.Join(args, "\n") + "\n"
		for _, want := range []string{
			"\n-F\n/dev/null\n",
			"\n-i\n" + key + "\n",
			"\nIdentitiesOnly=yes\n",
			"\nUserKnownHostsFile=" + knownHosts + "\n",
			"\nStrictHostKeyChecking=yes\n",
			"\nCheckHostIP=no\n",
			"\nBatchMode=yes\n",
			"\n-p\n9022\n",
			"\ngit@gitlab.test\n",
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("ssh call lacks %q:\n%s", strings.TrimSpace(want), call)
			}
		}
		sawReceivePack = sawReceivePack || strings.HasPrefix(args[len(args)-1], "git-receive-pack ")
	}
	if !sawReceivePack {
		t.Fatalf("the push did not go over ssh:\n%s", raw)
	}
}

func TestSSHNeedsTheKeyAndKnownHostsFiles(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][2]string{
		"no key":             {"", key},
		"no known hosts":     {key, ""},
		"missing known host": {key, filepath.Join(dir, "absent")},
	} {
		if _, err := sshCommand(args[0], args[1]); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}

	t.Setenv("GITSYNC_GITLAB_URL", "ssh://git@gitlab.test:9022/group/repo.git")
	t.Setenv("GITSYNC_GITHUB_URL", "https://github.com/owner/repo.git")
	t.Setenv("GITSYNC_GITLAB_TOKEN", "a token does not stand in for a key")
	if _, err := newSyncer(filepath.Join(dir, "cache.git"), []string{"refs/heads/master"}, true, t.Logf); err == nil || !strings.Contains(err.Error(), "ssh://") {
		t.Fatalf("an ssh:// GitLab URL without a key was accepted: %v", err)
	}
}

func TestRemoteURLsCarryNoSecrets(t *testing.T) {
	for raw, ok := range map[string]bool{
		"http://gitlab.example.com/group/repo.git":      true,
		"https://github.com/owner/repo.git":             true,
		"ssh://git@gitlab.example.com:9022/g/repo.git":  true,
		"ssh://gitlab.example.com/g/repo.git":           true,
		"https://oauth2:token@gitlab.example.com/g.git": false,
		"https://user@gitlab.example.com/g.git":         false,
		"ssh://git:secret@gitlab.example.com/g.git":     false,
	} {
		err := checkRemoteURL(raw)
		if (err == nil) != ok {
			t.Fatalf("%s: err %v, want accepted=%v", raw, err, ok)
		}
		if err != nil && (strings.Contains(err.Error(), ":token@") || strings.Contains(err.Error(), ":secret@")) {
			t.Fatalf("%s: the error repeats the secret: %v", raw, err)
		}
	}
}
