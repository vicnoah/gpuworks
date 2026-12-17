package provision

import (
	"strings"
	"testing"
)

func TestExistingAgentDetectsKubeNodeToken(t *testing.T) {
	found := parseExistingAgent("kube_token /opt/gpuworks\n")
	if !found.Found() {
		t.Fatal("expected Found() == true when kube_token is present")
	}
	if !found.Replaces("https://gw.example:8800") {
		t.Fatal("expected Replaces() == true when kube_token is present")
	}
	if !found.ReplacesNohup("/opt/gpuworks") {
		t.Fatal("expected ReplacesNohup(/opt/gpuworks) == true")
	}
	if found.ReplacesNohup("/data/gpuworks") {
		t.Fatal("expected ReplacesNohup(/data/gpuworks) == false for a separate state dir")
	}
	res := existingAgentResult(found, "https://gw.example:8800")
	if res.Status != "warn" || !strings.Contains(res.Message, "kube-node-token.json") {
		t.Fatalf("existingAgentResult = %+v, want warning mentioning kube-node-token.json", res)
	}
}
