package pluginbridge

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// readCounter counts the bytes read through it.
type readCounter struct {
	r *bytes.Reader
	n int
}

func (c *readCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// On a member of a control-plane cluster the bridge refuses an install and
// an upgrade with PLUGIN_CLUSTER_UNSUPPORTED before reading the package, and
// what is installed stays as it was; a bridge of a single server, over the
// same plugins directory, installs and upgrades as before.
func TestInstallAndUpgradeRefuseOnAClusterMember(t *testing.T) {
	w := newWorld(t, nil)
	install(t, w.open(), w.pkg("acme_backup", "1.0.0", nil), false)

	w.cluster = true
	b := w.open()
	for _, tc := range []struct {
		action, id string
		call       func(*readCounter) error
	}{
		{"install", "", func(r *readCounter) error {
			_, err := b.Install(context.Background(), r, InstallRequest{By: "admin"})
			return err
		}},
		{"upgrade", "acme_backup", func(r *readCounter) error {
			_, err := b.Upgrade(context.Background(), "acme_backup", r, UpgradeRequest{By: "admin"})
			return err
		}},
	} {
		r := &readCounter{r: bytes.NewReader(w.pkg("acme_backup", "2.0.0", nil))}
		err := tc.call(r)
		var pe *messages.ProductError
		if !errors.As(err, &pe) || pe.Code() != messages.ErrorPluginClusterUnsupported || pe.Params()["action"] != tc.action || pe.Params()["id"] != tc.id {
			t.Fatalf("%s on a cluster member = %v", tc.action, err)
		}
		if r.n != 0 {
			t.Fatalf("%s on a cluster member read %d bytes of the package", tc.action, r.n)
		}
	}
	if list := b.List(); len(list) != 1 || list[0].ID != "acme_backup" || list[0].Version != "1.0.0" {
		t.Fatalf("installed after the refusals = %+v", list)
	}

	w.cluster = false
	single := w.open()
	install(t, single, w.pkg("acme_off", "1.0.0", nil), false)
	if len(single.List()) != 2 {
		t.Fatalf("a single server's install after the refusals = %+v", single.List())
	}
}

// A cluster member decides that plugins are not installable and says so in
// what it reports: views offer no upgrade, and every catalog entry is not
// installable with PLUGIN_CLUSTER_UNSUPPORTED as its reason (install for a
// package not installed, upgrade naming the one installed), so nothing is
// pending either. The same directory on a single server offers both.
func TestAClusterMemberOffersNoUpgradeAndNothingInstallable(t *testing.T) {
	w := newWorld(t, nil)
	b := w.open()
	install(t, b, w.pkg("acme_backup", "1.0.0", nil), false)
	w.importIndex(b, 1, w.indexEntry("acme_backup", "1.1.0", nil), w.indexEntry("acme_vault", "3.0.0", nil))

	w.cluster = true
	member := w.open()
	if v := member.view("acme_backup"); slices.Contains(v.Actions, ActionUpgrade) || !slices.Contains(v.Actions, ActionUninstall) {
		t.Fatalf("actions on a cluster member = %v", v.Actions)
	}
	c, err := member.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Entries) != 2 {
		t.Fatalf("catalog on a cluster member = %+v", c)
	}
	for i, want := range []map[string]any{{"action": "upgrade", "id": "acme_backup"}, {"action": "install", "id": ""}} {
		e := c.Entries[i]
		if e.Installable || e.Unavailable == nil || e.Unavailable.Code != messages.ErrorPluginClusterUnsupported ||
			!maps.Equal(e.Unavailable.Params, want) || e.Best == nil {
			t.Fatalf("%s on a cluster member = %+v (unavailable %+v)", e.ID, e, e.Unavailable)
		}
	}
	if v := member.view("acme_backup"); v.Pending != "" {
		t.Fatalf("pending on a cluster member = %q", v.Pending)
	}

	w.cluster = false
	single := w.open()
	if v := single.view("acme_backup"); !slices.Contains(v.Actions, ActionUpgrade) {
		t.Fatalf("actions on a single server = %v", v.Actions)
	}
	c, err = single.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range c.Entries {
		if !e.Installable || e.Unavailable != nil {
			t.Fatalf("%s on a single server = %+v", e.ID, e)
		}
	}
}
