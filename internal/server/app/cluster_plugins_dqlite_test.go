//go:build linux && dqlite

package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// Making a cluster of a server with plugins installed, and preparing a join
// with such a data directory, are refused with CLUSTER_PLUGINS_INSTALLED
// naming them, before anything is written: no enrollment material and no
// join identity appear.
func TestClusterInitAndJoinRefuseInstalledPlugins(t *testing.T) {
	isCode := func(err error) bool {
		var pe *messages.ProductError
		return errors.As(err, &pe) && pe.Code() == messages.ErrorClusterPluginsInstalled && pe.Params()["plugins"] == "acme_backup"
	}

	data := t.TempDir()
	if err := os.Mkdir(filepath.Join(data, "gpuworks.db.dqlite"), 0o700); err != nil {
		t.Fatal(err)
	}
	installPluginLayout(t, data, "acme_backup", "1.0.0")
	if _, err := InitializeEnrollment(t.Context(), Config{DataDir: data}, "127.0.0.1:9443", "https://127.0.0.1:9443"); !isCode(err) {
		t.Fatalf("cluster-init with a plugin installed = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(data, enrollmentDirectory)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused cluster-init left enrollment material: %v", err)
	}

	joiner := t.TempDir()
	installPluginLayout(t, joiner, "acme_backup", "1.0.0")
	target := ClusterJoinTarget{ClusterID: "00112233445566778899aabbccddeeff", CAFingerprint: strings.Repeat("a", 64), Protocol: proto.ClusterProtocolVersion,
		Address: "192.0.2.2:9001", EnrollmentURL: "https://192.0.2.1:9443/api/v1/cluster/enrollment/certificate"}
	if _, err := PrepareClusterJoin(t.Context(), Config{DataDir: joiner}, target); !isCode(err) {
		t.Fatalf("join with a plugin installed = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(joiner, "gpuworks.db.join")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused join published its identity: %v", err)
	}
}
