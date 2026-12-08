package proto

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The other ranks' last output on a multi-node failure (ADR 0057,
// 2026-12-02 revision) is a typed list on the failure: rank, node and
// evidence per rank, under the key "peers", omitted when empty.
func TestRuntimeFailurePeersWireJSON(t *testing.T) {
	rank := 0
	f := RuntimeFailure{
		Code: ErrorEngineHealthTimeout, Phase: PhaseHealthCheck, Rank: &rank,
		Peers: []PeerOutput{{Rank: 1, Node: "gpu-b", Evidence: []string{"SymmMemCommunicator: Device capability 8.6 not supported"}}},
	}
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"code":"ENGINE_HEALTH_TIMEOUT","phase":"health_check","rank":0,` +
		`"peers":[{"rank":1,"node":"gpu-b","evidence":["SymmMemCommunicator: Device capability 8.6 not supported"]}]}`
	if string(raw) != want {
		t.Fatalf("wire = %s\nwant  %s", raw, want)
	}
	var back RuntimeFailure
	if err := json.Unmarshal(raw, &back); err != nil || !reflect.DeepEqual(back, f) {
		t.Fatalf("round trip = %+v, %v", back, err)
	}
	// A failure from before peers existed reads with none.
	var old RuntimeFailure
	if err := json.Unmarshal([]byte(`{"code":"ENGINE_HEALTH_TIMEOUT","phase":"health_check","evidence":["a"]}`), &old); err != nil || old.Peers != nil {
		t.Fatalf("old shape = %+v, %v", old, err)
	}
}

// Peers are bounded like the failure's own evidence: at most
// MaxFailurePeers ranks, each with at most MaxFailureEvidence lines of at
// most MaxFailureEvidenceChars bytes, the newest kept. A rank with no lines
// says nothing and is dropped.
func TestRuntimeFailurePeersBounded(t *testing.T) {
	long := strings.Repeat("显", 200)
	f := RuntimeFailure{Code: ErrorEngineHealthTimeout}
	for i := 0; i < MaxFailurePeers+3; i++ {
		f.Peers = append(f.Peers, PeerOutput{Rank: i + 1, Node: "n", Evidence: []string{"1", "2", "3", "4", long}})
	}
	f.Peers = append([]PeerOutput{{Rank: 9, Node: "silent"}}, f.Peers...)
	b := f.Bounded()
	if len(b.Peers) != MaxFailurePeers || b.Peers[0].Rank != 1 {
		t.Fatalf("peers = %+v", b.Peers)
	}
	for _, peer := range b.Peers {
		if len(peer.Evidence) != MaxFailureEvidence || peer.Evidence[0] != "3" {
			t.Fatalf("peer evidence = %q", peer.Evidence)
		}
		last := peer.Evidence[len(peer.Evidence)-1]
		if len(last) > MaxFailureEvidenceChars || !strings.HasSuffix(last, "…") {
			t.Fatalf("clipped = %q (%d bytes)", last, len(last))
		}
	}
	if len(f.Peers[1].Evidence) != 5 {
		t.Fatal("Bounded changed its receiver's peers")
	}
	// The whole failure stays small whatever the ranks printed.
	raw, _ := json.Marshal(b)
	if len(raw) > 8<<10 {
		t.Fatalf("a bounded failure with peers is %d bytes", len(raw))
	}
}
