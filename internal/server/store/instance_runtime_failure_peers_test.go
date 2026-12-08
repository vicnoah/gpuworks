package store

import (
	"encoding/json"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
)

// A failure row written before peers existed reads with none, and one the
// server writes with the other ranks' output stores them bounded (ADR 0057,
// 2026-12-02 revision).
func TestRuntimeFailurePeersReadOldRowsAndStoreBounded(t *testing.T) {
	s := newTestStore(t)
	old := `{"code":"ENGINE_HEALTH_TIMEOUT","phase":"health_check","evidence":["vLLM is using nccl==2.31.2"]}`
	if _, err := s.CreateInstance(&Instance{UUID: "old-row", DeploymentID: fixtureDeploymentID(t, s), State: proto.InstFailed, RuntimeFailure: old}); err != nil {
		t.Fatal(err)
	}
	in, err := s.InstanceByUUID("old-row")
	if err != nil {
		t.Fatal(err)
	}
	if f := in.Failure(); f == nil || f.Code != proto.ErrorEngineHealthTimeout || f.Peers != nil {
		t.Fatalf("old row = %+v", f)
	}

	if _, err := s.CreateInstance(&Instance{UUID: "leader", DeploymentID: fixtureDeploymentID(t, s), State: proto.InstStarting}); err != nil {
		t.Fatal(err)
	}
	rank := 0
	failure := proto.RuntimeFailure{Code: proto.ErrorEngineHealthTimeout, Phase: proto.PhaseHealthCheck, Rank: &rank, Node: "gpu-a"}
	for i := 1; i <= proto.MaxFailurePeers+1; i++ {
		failure.Peers = append(failure.Peers, proto.PeerOutput{Rank: i, Node: "gpu-b", Evidence: []string{"a", "b", "c", strings.Repeat("x", 1000)}})
	}
	if err := s.SetInstanceFailed("leader", failure, "rank 0 on gpu-a failed: health check timed out"); err != nil {
		t.Fatal(err)
	}
	in, _ = s.InstanceByUUID("leader")
	f := in.Failure()
	if f == nil || len(f.Peers) != proto.MaxFailurePeers || f.Peers[0].Rank != 1 || f.Peers[0].Node != "gpu-b" {
		t.Fatalf("stored peers = %+v", f)
	}
	for _, peer := range f.Peers {
		if len(peer.Evidence) != proto.MaxFailureEvidence || len(peer.Evidence[2]) > proto.MaxFailureEvidenceChars {
			t.Fatalf("stored peer is unbounded: %+v", peer)
		}
	}
}

// AddFailurePeers puts peers on a failed row's failure once, with one
// timeline event, and leaves alone a row that is not failed, has no failure, or
// already carries peers.
func TestAddFailurePeersChangesOnlyAFailureWithoutPeers(t *testing.T) {
	s := newTestStore(t)
	peers := []proto.PeerOutput{{Rank: 1, Node: "gpu-b", Evidence: []string{"SymmMemCommunicator: Device capability 8.6 not supported", strings.Repeat("y", 1000)}}}
	if _, err := s.CreateInstance(&Instance{UUID: "starting", DeploymentID: fixtureDeploymentID(t, s), State: proto.InstStarting}); err != nil {
		t.Fatal(err)
	}
	if wrote, err := s.AddFailurePeers("starting", peers); err != nil || wrote {
		t.Fatalf("a starting row = %v, %v", wrote, err)
	}
	if _, err := s.CreateInstance(&Instance{UUID: "leader", DeploymentID: fixtureDeploymentID(t, s), State: proto.InstStarting}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInstanceFailed("leader", proto.RuntimeFailure{Code: proto.ErrorEngineHealthTimeout, Phase: proto.PhaseHealthCheck}, "health check timed out"); err != nil {
		t.Fatal(err)
	}
	before, err := s.InstanceEventsByUUID("leader", 0)
	if err != nil {
		t.Fatal(err)
	}
	if wrote, err := s.AddFailurePeers("leader", peers); err != nil || !wrote {
		t.Fatalf("the failed leader = %v, %v", wrote, err)
	}
	in, _ := s.InstanceByUUID("leader")
	f := in.Failure()
	if f == nil || f.Code != proto.ErrorEngineHealthTimeout || len(f.Peers) != 1 || f.Peers[0].Rank != 1 || len(f.Peers[0].Evidence[1]) > proto.MaxFailureEvidenceChars {
		t.Fatalf("failure = %+v", f)
	}
	// The failure with the peers is appended once, in the shape of a failed
	// transition's event, as when the server fails the generation; the
	// folded timeline shows it in place of the agent's failure.
	after, _ := s.InstanceEventsByUUID("leader", 0)
	if len(after) != len(before)+1 {
		t.Fatalf("adding peers recorded %d events, want 1", len(after)-len(before))
	}
	timeline, _ := s.InstanceTimeline("leader", 0, 50)
	newest := timeline[0]
	var params map[string]any
	if err := json.Unmarshal([]byte(newest.Data), &params); err != nil {
		t.Fatal(err)
	}
	if ev := EventFailure(params); newest.Code != instanceEventStateChanged || params["state"] != proto.InstFailed || params["detail"] != "health check timed out" ||
		ev == nil || ev.Code != proto.ErrorEngineHealthTimeout || len(ev.Peers) != 1 || ev.Peers[0].Rank != 1 {
		t.Fatalf("newest timeline entry = %s %v", newest.Code, params)
	}
	if wrote, err := s.AddFailurePeers("leader", []proto.PeerOutput{{Rank: 2, Evidence: []string{"other"}}}); err != nil || wrote {
		t.Fatalf("a second write = %v, %v", wrote, err)
	}
	if again, _ := s.InstanceEventsByUUID("leader", 0); len(again) != len(after) {
		t.Fatal("a refused write recorded an event")
	}
	if in, _ := s.InstanceByUUID("leader"); in.Failure().Peers[0].Rank != 1 {
		t.Fatalf("peers were replaced: %+v", in.Failure().Peers)
	}
}

// Only the server fills peers: a failure an agent reports is stored without
// them, on the row and on its event.
func TestAgentReportedFailureDropsPeers(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateInstance(&Instance{UUID: "agent-failed", DeploymentID: fixtureDeploymentID(t, s), State: proto.InstStarting}); err != nil {
		t.Fatal(err)
	}
	failure := &proto.RuntimeFailure{Code: proto.ErrorEngineHealthTimeout, Phase: proto.PhaseHealthCheck,
		Peers: []proto.PeerOutput{{Rank: 1, Node: "forged", Evidence: []string{"made up"}}}}
	if err := s.UpdateInstanceStatus(proto.InstanceStatus{UUID: "agent-failed", State: proto.InstFailed, Message: "health check timed out", RuntimeFailure: failure}); err != nil {
		t.Fatal(err)
	}
	in, _ := s.InstanceByUUID("agent-failed")
	if f := in.Failure(); f == nil || f.Code != proto.ErrorEngineHealthTimeout || f.Peers != nil {
		t.Fatalf("stored agent failure = %+v", f)
	}
	evs, _ := s.InstanceTimeline("agent-failed", 0, 10)
	for _, ev := range evs {
		if strings.Contains(ev.Data, "forged") {
			t.Fatalf("an event kept the agent's peers: %s", ev.Data)
		}
	}
}
