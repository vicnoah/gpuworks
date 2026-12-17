package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/extsign"
)

// On a database that belongs to a control-plane cluster, install and
// upgrade refuse with PLUGIN_CLUSTER_UNSUPPORTED before the package is
// read, and leave what is installed as it was; on a single server's
// database they run (the other tests of this package).
func TestPluginInstallAndUpgradeRefuseOnAClusterDatabase(t *testing.T) {
	e := newPluginEnv(t, testPluginSite)
	e.install("1.0.0")
	e.withStore(func(st *store.Store) {
		if _, err := st.InitializeClusterIdentity(context.Background(), store.ClusterIdentity{ClusterID: strings.Repeat("a", 32),
			CAFingerprint: strings.Repeat("b", 64), Protocol: store.ClusterProtocolVersion}); err != nil {
			t.Fatal(err)
		}
	})
	v2 := e.writePackage("v2.gwpkg", extsign.Package(t, e.pub, extsign.Minimal("acme", "acme_backup", "2.0.0")))
	for _, tc := range []struct{ command, action string }{{"install", "install"}, {"upgrade", "upgrade"}} {
		_, err := e.run(tc.command, "--file", v2)
		var pe *messages.ProductError
		if !errors.As(err, &pe) || pe.Code() != messages.ErrorPluginClusterUnsupported || pe.Params()["action"] != tc.action || pe.Params()["id"] != "" {
			t.Fatalf("%s on a cluster database = %v", tc.command, err)
		}
	}
	out, err := e.run("list")
	if err != nil || !strings.Contains(out, "1.0.0") || strings.Contains(out, "2.0.0") {
		t.Fatalf("list after the refusals = %q %v", out, err)
	}
}
