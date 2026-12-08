package selfinstall

import (
	"context"
	"net"
	"testing"
)

// The kernel may hand a fixture server the very port freeAddr reserved for
// the installation (freeAddr closes its listener at once), and upgrade then
// finds the installation's address held when it binds it after stopping the
// service. Here the first listener a fixture server is offered is on the
// installation's address, every time, so a fixture that does not keep off
// reserved addresses always fails the upgrade.
//
//	go test -count=20 -run '^TestUpgradeFromAMirrorOfferedTheInstallationsAddress$' ./internal/server/selfinstall/
func TestUpgradeFromAMirrorOfferedTheInstallationsAddress(t *testing.T) {
	h := newHarness(t, t.TempDir())
	existing := h.writeExistingInstall("v1.0.0")
	offered := false
	h.listen = func() (net.Listener, error) {
		if !offered {
			offered = true
			return net.Listen("tcp", existing.Addr)
		}
		return net.Listen("tcp", "127.0.0.1:0")
	}
	mirror := h.newChannelMirror()
	if !offered {
		t.Fatal("the mirror was never offered the installation's address: the collision was not exercised")
	}
	if got := mirror.Listener.Addr().String(); got == existing.Addr {
		t.Fatalf("the mirror listens on the installation's address %s", got)
	}
	publishChannel(t, channelRelease{releaseID: "v2.0.0", binary: []byte("new binary")}, mirror)
	h.useChannel(mirror)

	report, err := h.installer.Upgrade(context.Background(), channelReq())
	if err != nil {
		t.Fatalf("upgrade: %v (stderr: %s)", err, h.errOut.String())
	}
	if report.To != "v2.0.0" || readFile(t, h.layout.Binary()) != "new binary" {
		t.Fatalf("report = %+v, binary = %q", report, readFile(t, h.layout.Binary()))
	}
}
