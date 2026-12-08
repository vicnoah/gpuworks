package obsingest

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/logstore"
)

// LastOutput gives an instance's newest container lines oldest first, at
// most the asked count, without blank lines, other instances' lines or the
// agent's own lines filed under it.
func TestLastOutputIsTheInstancesNewestContainerLines(t *testing.T) {
	st, err := logstore.OpenSQLite(filepath.Join(t.TempDir(), "logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	o := &Pipeline{logs: st}
	now := time.Now().UnixMilli()
	o.IngestLogs("node-1", []proto.LogLine{
		{Instance: "follower", TimeMS: now, Line: "world_size=2 rank=1"},
		{Instance: "follower", TimeMS: now + 1, Line: "SymmMemCommunicator: Device capability 8.6 not supported"},
		{Instance: "follower", TimeMS: now + 2, Line: "   "},
		{Instance: "follower", TimeMS: now + 3, Line: "Error: No such container: gpuworks-follower", Source: logstore.SourceAgent},
		{Instance: "leader", TimeMS: now + 4, Line: "leader line"},
		{Instance: "follower", TimeMS: now + 5, Line: "FlashInfer All Reduce is disabled"},
	})
	got := o.LastOutput("follower", 2)
	want := []string{"SymmMemCommunicator: Device capability 8.6 not supported", "FlashInfer All Reduce is disabled"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("last output = %q, want %q", got, want)
	}
	if got := o.LastOutput("nobody", 3); got != nil {
		t.Fatalf("an instance without output = %q", got)
	}
}
