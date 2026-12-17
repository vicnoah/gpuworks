//go:build linux && dqlite

package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/app"
	"gpuworks.ai/gpuworks/internal/server/messages"
)

// Members started on their data directories from before a restore elect a
// leader on the old data but do not serve business: they ask the restored
// member for its cluster generation, see a higher one under the same cluster
// ID and refuse with cluster_data_superseded (GWKS-933, ADR 0137). Before
// the fix the two old members answered readyz 200 on the old data about 27 s
// after they started, a second cluster under the same cluster ID. The
// restored cluster serves again once its rejoined members come back.
//
//	GPUWORKS_DQLITE_BIN=<helper> GPUWORKS_TEST_STRICT=1 go test -tags=dqlite,nosqlite3 ./internal/server/cli -count=1 -timeout 40m -run '^TestMembersOnDataFromBeforeARestoreRefuseBusiness$'
func TestMembersOnDataFromBeforeARestoreRefuseBusiness(t *testing.T) {
	members := newThreeMemberServeCluster(t)
	taker, old := members[0], members[1:]
	ctx := t.Context()
	backup, err := app.BackupCluster(ctx, taker.cfg(), app.ClusterBackupOptions{Dir: t.TempDir(), Timeout: 2 * time.Minute})
	if err != nil {
		taker.dump(t)
		t.Fatal(err)
	}
	for _, m := range members {
		if err, _ := m.stop(t, time.Minute); err != nil {
			m.dump(t)
			t.Fatalf("%s stopped with %v", m.name, err)
		}
	}
	if err := os.Rename(taker.data, taker.data+".before-restore"); err != nil {
		t.Fatal(err)
	}
	result, err := app.RestoreClusterMember(ctx, taker.cfg(), backup.Path, app.ClusterRestoreOptions{Timeout: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation == 0 {
		t.Fatal("the restore wrote no cluster generation")
	}
	if got := enrollmentGeneration(t, taker); got != result.Generation {
		t.Fatalf("restored member's identity generation = %d, want %d", got, result.Generation)
	}
	taker.start(t)
	taker.awaitStatus(t, "/api/v1/readyz", http.StatusOK, 3*time.Minute)

	token := taker.login(t)
	joiners := []*clusterServeMember{newClusterServeMember(t, "rejoined-a"), newClusterServeMember(t, "rejoined-b")}
	var sessions []*app.ClusterRaftSession
	for _, joiner := range joiners {
		sessions = append(sessions, joiner.join(t, ctx, taker.invite(t, token, joiner)))
	}
	for i, joiner := range joiners {
		if err := sessions[i].Close(); err != nil {
			t.Fatalf("closing %s's join: %v", joiner.name, err)
		}
		joiner.start(t)
	}
	for _, m := range append([]*clusterServeMember{taker}, joiners...) {
		m.awaitStatus(t, "/api/v1/readyz", http.StatusOK, 4*time.Minute)
	}
	for _, joiner := range joiners {
		if got := enrollmentGeneration(t, joiner); got != result.Generation {
			t.Fatalf("%s's identity generation = %d, want the restored %d", joiner.name, got, result.Generation)
		}
	}

	// The operator stops the rejoined members and starts the old ones on
	// their data directories from before the restore.
	for _, joiner := range joiners {
		if err, _ := joiner.stop(t, time.Minute); err != nil {
			joiner.dump(t)
			t.Fatalf("%s stopped with %v", joiner.name, err)
		}
	}
	for _, m := range old {
		m.start(t)
	}
	for _, m := range old {
		awaitSupersededRefusal(t, m, 3*time.Minute)
	}
	// The refusal stands: neither old member serves business afterwards.
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		for _, m := range old {
			if status, refusal, _, err := m.readyz(); err == nil && (status == http.StatusOK || refusal != proto.RefusalDataSuperseded) {
				m.dump(t)
				t.Fatalf("%s answered readyz %d with refusal %q after it was superseded", m.name, status, refusal)
			}
		}
	}
	for _, m := range old {
		logged, _ := os.ReadFile(m.log)
		if !strings.Contains(string(logged), "this member's data is superseded by a restore of the cluster") {
			m.dump(t)
			t.Fatalf("%s did not log its supersession", m.name)
		}
	}
	// The restored member is not affected by the old members' questions.
	logged, _ := os.ReadFile(taker.log)
	if strings.Contains(string(logged), "this member's data is superseded") {
		taker.dump(t)
		t.Fatal("the restored member took itself for superseded")
	}

	// The operator stops the old members and brings the rejoined ones back;
	// the restored cluster serves again.
	for _, m := range old {
		if err, _ := m.stop(t, time.Minute); err != nil {
			m.dump(t)
			t.Fatalf("%s stopped with %v", m.name, err)
		}
	}
	for _, joiner := range joiners {
		joiner.start(t)
	}
	for _, m := range append([]*clusterServeMember{taker}, joiners...) {
		m.awaitStatus(t, "/api/v1/readyz", http.StatusOK, 4*time.Minute)
	}
}

// awaitSupersededRefusal waits until m answers readyz 503 with the
// supersession refusal and product code, failing at once if m answers 200
// first.
func awaitSupersededRefusal(t *testing.T, m *clusterServeMember, bound time.Duration) {
	t.Helper()
	m.await(t, "readyz refusing with "+proto.RefusalDataSuperseded, bound, func() bool {
		status, refusal, body, err := m.readyz()
		if err != nil {
			return false
		}
		if status == http.StatusOK {
			m.dump(t)
			t.Fatalf("%s served business on data from before the restore", m.name)
		}
		if strings.HasPrefix(refusal, proto.RefusalDataSuperseded+" ") {
			t.Fatalf("%s refused with %s", m.name, refusal)
		}
		if refusal != proto.RefusalDataSuperseded {
			return false
		}
		if status != http.StatusServiceUnavailable || !strings.Contains(body, messages.ErrorClusterDataSuperseded) {
			t.Fatalf("%s refused with %d %q, want 503 with %s", m.name, status, body, messages.ErrorClusterDataSuperseded)
		}
		return true
	})
}

// readyz returns m's readyz status, refusal code and body; a supersession
// refusal carrying Retry-After reads as another refusal.
func (m *clusterServeMember) readyz() (int, string, string, error) {
	client := &http.Client{Timeout: 3 * time.Second}
	response, err := client.Get("http://" + m.http + "/api/v1/readyz")
	if err != nil {
		return 0, "", "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		return 0, "", "", err
	}
	refusal := response.Header.Get(proto.RefusalHeader)
	if refusal == proto.RefusalDataSuperseded && response.Header.Get("Retry-After") != "" {
		// The refusal persists until an operator acts: no Retry-After.
		refusal += " with Retry-After"
	}
	return response.StatusCode, refusal, string(body), nil
}

// enrollmentGeneration reads the cluster generation in m's member identity.
func enrollmentGeneration(t *testing.T, m *clusterServeMember) uint64 {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(m.data, "cluster-enrollment", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var identity struct {
		Generation uint64 `json:"generation"`
	}
	if err := json.Unmarshal(raw, &identity); err != nil {
		t.Fatal(err)
	}
	return identity.Generation
}
