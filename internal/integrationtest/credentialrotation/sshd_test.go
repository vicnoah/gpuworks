package credentialrotation

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"gpuworks.ai/gpuworks/internal/server/provision"
)

// recordingSSHD is a host's sshd for the ssh node: it admits the public keys
// in its authorized_keys file, the way OpenSSH reads that file on every
// login, records the fingerprint of every key a client offers, and answers
// the commands the server's probe and recovery send as the host they ran on
// would. A command it does not know fails the test instead of passing.
type recordingSSHD struct {
	t        *testing.T
	user     string
	keyFile  string
	port     int
	listener net.Listener
	workers  sync.WaitGroup

	mu       sync.Mutex
	offered  []string // fingerprints, in order
	accepted []string
	commands []string
	// host answers what the agent's host looks like: whether its agent
	// runs, the token and server its unit carries, and what a restart does.
	host sshHost
	// bare is a host with no agent and none of the tools a precheck looks
	// for: every command fails as not found (exit 127), and none fails the
	// test. A precheck still logs in and reports each check as failed.
	bare bool
}

// sshHost is the agent host behind the sshd.
type sshHost struct {
	running   func() bool
	unitToken func() string
	server    string
	restart   func()
}

func newRecordingSSHD(t *testing.T) *recordingSSHD {
	t.Helper()
	hostKey, err := provision.GeneratePlatformKey("credential-rotation-sshd")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey([]byte(hostKey.PrivatePEM))
	if err != nil {
		t.Fatal(err)
	}
	d := &recordingSSHD{t: t, user: "ops", keyFile: filepath.Join(t.TempDir(), ".ssh", "authorized_keys")}
	writeFile(t, d.keyFile, "")
	config := &ssh.ServerConfig{PublicKeyCallback: d.admit}
	config.AddHostKey(signer)
	d.listener, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d.port = d.listener.Addr().(*net.TCPAddr).Port
	d.workers.Add(1)
	go d.accept(config)
	t.Cleanup(func() { _ = d.listener.Close(); d.workers.Wait() })
	return d
}

// authorize appends one authorized_keys line, as an operator does.
func (d *recordingSSHD) authorize(t testing.TB, publicKey string) {
	t.Helper()
	f, err := os.OpenFile(d.keyFile, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.TrimSpace(publicKey) + "\n"); err != nil {
		t.Fatal(err)
	}
}

func (d *recordingSSHD) admit(meta ssh.ConnMetadata, offered ssh.PublicKey) (*ssh.Permissions, error) {
	fingerprint := ssh.FingerprintSHA256(offered)
	d.mu.Lock()
	d.offered = append(d.offered, fingerprint)
	d.mu.Unlock()
	contents, err := os.ReadFile(d.keyFile)
	if err != nil {
		return nil, err
	}
	for len(contents) > 0 {
		key, _, _, rest, err := ssh.ParseAuthorizedKey(contents)
		if err != nil {
			break
		}
		if meta.User() == d.user && bytes.Equal(key.Marshal(), offered.Marshal()) {
			d.mu.Lock()
			d.accepted = append(d.accepted, fingerprint)
			d.mu.Unlock()
			return nil, nil
		}
		contents = rest
	}
	return nil, errors.New("key not in authorized_keys")
}

// since returns the fingerprints offered and accepted, and the commands run,
// after the counts a previous snapshot returned.
type sshdSnapshot struct{ offered, accepted, commands int }

func (d *recordingSSHD) mark() sshdSnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	return sshdSnapshot{len(d.offered), len(d.accepted), len(d.commands)}
}

func (d *recordingSSHD) since(s sshdSnapshot) (offered, accepted, commands []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.offered[s.offered:]...), append([]string(nil), d.accepted[s.accepted:]...), append([]string(nil), d.commands[s.commands:]...)
}

func (d *recordingSSHD) setHost(h sshHost) {
	d.mu.Lock()
	d.host = h
	d.mu.Unlock()
}

func (d *recordingSSHD) accept(config *ssh.ServerConfig) {
	defer d.workers.Done()
	for {
		conn, err := d.listener.Accept()
		if err != nil {
			return
		}
		d.workers.Add(1)
		go func() {
			defer d.workers.Done()
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
			server, channels, requests, err := ssh.NewServerConn(conn, config)
			if err != nil {
				return
			}
			defer server.Close()
			go ssh.DiscardRequests(requests)
			for ch := range channels {
				if ch.ChannelType() != "session" {
					_ = ch.Reject(ssh.UnknownChannelType, "session channels only")
					continue
				}
				channel, reqs, err := ch.Accept()
				if err != nil {
					continue
				}
				d.workers.Add(1)
				go func() {
					defer d.workers.Done()
					defer channel.Close()
					for req := range reqs {
						var payload struct{ Command string }
						if req.Type != "exec" || ssh.Unmarshal(req.Payload, &payload) != nil {
							_ = req.Reply(false, nil)
							continue
						}
						_ = req.Reply(true, nil)
						out, status := d.run(payload.Command)
						_, _ = channel.Write([]byte(out))
						_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{status}))
						return
					}
				}()
			}
		}()
	}
}

// bareHost makes d a bare host (recordingSSHD.bare).
func (d *recordingSSHD) bareHost() {
	d.mu.Lock()
	d.bare = true
	d.mu.Unlock()
}

// run answers one command as the agent's host.
func (d *recordingSSHD) run(command string) (string, uint32) {
	d.mu.Lock()
	d.commands = append(d.commands, command)
	host, bare := d.host, d.bare
	d.mu.Unlock()
	if bare {
		return "sh: 1: not found\n", 127
	}
	switch {
	case strings.HasPrefix(command, "test -x ") && strings.Contains(command, "gpuworks-agent") && strings.HasSuffix(command, "&& echo installed || echo missing"):
		return "installed\n", 0
	case strings.HasPrefix(command, "token="):
		// The probe names this node's token; the unit carries the one the
		// host was installed with.
		if !strings.HasPrefix(command, "token='"+host.unitToken()+"'\n") {
			return "cannot verify agent process ownership for the target directory\n", 1
		}
		if host.running() {
			return "systemd\n", 0
		}
		return "not-running\n", 0
	case command == "uname -s":
		return "Linux\n", 0
	case command == "command -v systemctl >/dev/null 2>&1 && systemctl cat gpuworks-agent >/dev/null 2>&1":
		return "", 0
	case strings.Contains(command, `[ "$(gw_unit_value TOKEN)" = `):
		if strings.HasSuffix(command, `= '`+host.unitToken()+`' ]`) {
			return "", 0
		}
		return "", 1
	case strings.HasSuffix(command, "gw_unit_value SERVER"):
		return host.server + "\n", 0
	case command == "id -u":
		return "0\n", 0
	case command == "systemctl restart gpuworks-agent":
		host.restart()
		return "", 0
	default:
		d.t.Errorf("the ssh node's host got a command it does not know: %q", command)
		return "unsupported fixture command\n", 127
	}
}
