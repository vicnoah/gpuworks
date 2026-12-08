//go:build linux && dqlite

package cluster

import (
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// serve and the cluster commands start the database process as this
// process, with this process's environment; only an explicit account drops
// it, and then to a fixed environment that carries nothing of this one's
// (docs/adr/0107 decision 4).
func TestHelperCommandRunsAsAnotherAccountOnlyWhenAsked(t *testing.T) {
	fakeHelper(t, `exit 0`)
	t.Setenv("GWKS_SECRET_FOR_TEST", "must-not-reach-the-service-account")
	own, err := helperCommand(nil, "--dir", "/d")
	if err != nil {
		t.Fatal(err)
	}
	if own.SysProcAttr.Credential != nil {
		t.Fatalf("serve's database process runs as %+v", own.SysProcAttr.Credential)
	}
	if own.Env != nil {
		t.Fatalf("serve's database process got a fixed environment %v", own.Env)
	}
	dropped, err := helperCommandAs(nil, &HelperAccount{UID: 990, GID: 991}, "--dir", "/d")
	if err != nil {
		t.Fatal(err)
	}
	cred := dropped.SysProcAttr.Credential
	if cred == nil || cred.Uid != 990 || cred.Gid != 991 || cred.Groups == nil || len(cred.Groups) != 0 || cred.NoSetGroups {
		t.Fatalf("credential = %+v, want uid 990 gid 991 and no supplementary groups", cred)
	}
	if dropped.SysProcAttr.Pdeathsig != syscall.SIGKILL {
		t.Fatalf("the dropped process does not die with this one: %+v", dropped.SysProcAttr)
	}
	want := []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/", "LANG=C", roleRecordsEnv + "=1"}
	if !slices.Equal(dropped.Env, want) {
		t.Fatalf("environment = %v, want %v", dropped.Env, want)
	}
	for _, v := range dropped.Env {
		if strings.Contains(v, "GWKS_SECRET_FOR_TEST") {
			t.Fatal("this process's environment reached the dropped database process")
		}
	}
	if os.Getenv("GWKS_SECRET_FOR_TEST") == "" {
		t.Fatal("test setup")
	}
}
