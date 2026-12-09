package deployment

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/placement"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

const cuda13Runner = "gpuworks/gpuworks-runner:cuda13.0-vllm0.30.0-r4"

// driverNode is an NVIDIA node status reporting driver and its CUDA version.
func driverNode(uuid, driver, cuda string) proto.NodeStatus {
	return proto.NodeStatus{Sys: proto.SysInfo{Hostname: uuid, Arch: "amd64", GPUVendor: "nvidia", GPUDriver: driver, NvidiaDriver: driver, Framework: "cuda", FrameworkVersion: cuda, RuntimeDriver: "docker"},
		GPUs: []proto.GPUInfo{{Index: 0, UUID: "GPU-" + uuid, Name: "NVIDIA H100", Vendor: "nvidia", ArchID: "sm_90", ComputeCapability: "9.0", MemoryTotalBytes: 80 << 30, DriverVersion: driver, Healthy: true}}}
}

// driverRig is a store with the CUDA 13 runner registered under source, a
// template pinned to it, and one node per status; the request names no node.
func driverRig(t *testing.T, name, source string, nodes ...proto.NodeStatus) (*Service, *store.Store, dto.DeployRequest) {
	t.Helper()
	st, err := store.Open(memdb.DSN(t, "driver_floor_"+name), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.UpsertImage(&store.Image{
		Engine: "vllm", EngineVersion: "0.30.0", Framework: "cuda", FrameworkVersion: "13.0", Arch: "multi",
		ImageRef: cuda13Runner, Source: source, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	for _, status := range nodes {
		if _, err := st.RegisterNode(status.Sys.Hostname, store.HashToken(status.Sys.Hostname), status.Sys.Hostname); err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateNodeStatus(status.Sys.Hostname, status); err != nil {
			t.Fatal(err)
		}
	}
	catalog := deploymentFlatFixture()
	catalog.Specs[0].Engine, catalog.Specs[0].Image, catalog.Specs[0].Args, catalog.Specs[0].PreStartArgv = "vllm", cuda13Runner, `["--max-model-len","4096"]`, ""
	if err := st.ReconcileInferenceCatalog([]store.InferenceModel{catalog}); err != nil {
		t.Fatal(err)
	}
	template, err := st.InferenceModelByModelID(catalog.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	model, err := st.UpsertModel(&store.Model{Source: "modelscope", SourceID: "Acme/Deploy-FP8", Name: "deploy", WeightBytes: 4 << 30})
	if err != nil {
		t.Fatal(err)
	}
	s := New(Deps{Store: st, Online: func(string) bool { return true }})
	return s, st, dto.DeployRequest{Name: "driver", ModelID: model.ID, TemplateID: template.ID,
		TemplateSpecSource: "upstream", TemplateSpecName: "fp8-balanced", Placement: &placement.Document{}, QuickParams: map[string]any{}}
}

func hasWarningCode(warnings []messages.Warning, code string) bool {
	for _, w := range warnings {
		if w.Code == code {
			return true
		}
	}
	return false
}

// GWKS-608: a template pinned to the platform's CUDA 13 runner on a 550 node
// is refused at evaluate and at create, before the model is registered or
// anything pulled; on a 580 node it is accepted.
func TestTemplateImageBelowTheDriverFloorIsRefused(t *testing.T) {
	ctx := context.Background()
	s, _, req := driverRig(t, "refused", "official", driverNode("old-node", "550.144.03", "12.4"), driverNode("new-node", "580.126.09", "13.0"))

	req.NodeUUID = "old-node"
	resp, err := s.Evaluate(ctx, store.DefaultTenantID, dto.EvaluateRequest{DeployRequest: req})
	if err != nil {
		t.Fatal(err)
	}
	if resp.OK || !hasWarningCode(resp.Warnings, messages.WarningImageDriverTooOld) {
		t.Fatalf("550 evaluate ok=%t warnings=%+v, want a refusal with IMAGE_DRIVER_TOO_OLD", resp.OK, resp.Warnings)
	}
	_, createErr := s.Create(ctx, testCaller, req)
	var refusal *messages.ProductError
	if !errors.As(createErr, &refusal) || refusal.Code() != messages.ErrorImageDriverTooOld || KindOf(createErr) != KindInvalid {
		t.Fatalf("550 create = %v, want an invalid IMAGE_DRIVER_TOO_OLD", createErr)
	}
	want := map[string]any{"image": cuda13Runner, "framework": "cuda", "framework_version": "13.0", "minimum_driver": 580, "driver": "550.144.03", "node": "old-node"}
	for key, value := range want {
		if refusal.Params()[key] != value {
			t.Errorf("create param %s = %#v, want %#v", key, refusal.Params()[key], value)
		}
	}

	req.NodeUUID = "new-node"
	resp, err = s.Evaluate(ctx, store.DefaultTenantID, dto.EvaluateRequest{DeployRequest: req})
	if err != nil || !resp.OK || hasWarningCode(resp.Warnings, messages.WarningImageDriverTooOld) || hasWarningCode(resp.Warnings, messages.WarningImageDriverCompatibility) {
		t.Fatalf("580 evaluate ok=%t warnings=%+v errors=%+v err=%v, want a clean preview", resp.OK, resp.Warnings, resp.Errors, err)
	}
	if _, err := s.Create(ctx, testCaller, req); err != nil {
		t.Fatalf("580 create = %v", err)
	}
}

// An image a user registered stays advisory: the preview says what the node
// has and what the image asks for, and the create goes ahead.
func TestUserImageBelowTheDriverFloorStaysAdvisory(t *testing.T) {
	ctx := context.Background()
	s, _, req := driverRig(t, "advisory", "custom", driverNode("old-node", "550.144.03", "12.4"))
	req.NodeUUID = "old-node"
	resp, err := s.Evaluate(ctx, store.DefaultTenantID, dto.EvaluateRequest{DeployRequest: req})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.OK || !hasWarningCode(resp.Warnings, messages.WarningImageDriverCompatibility) || hasWarningCode(resp.Warnings, messages.WarningImageDriverTooOld) {
		t.Fatalf("evaluate ok=%t warnings=%+v errors=%+v, want a deployable preview with the advisory", resp.OK, resp.Warnings, resp.Errors)
	}
	// A caller that creates without evaluating first gets the same advisory,
	// code and params, on the create's result (GWKS-625).
	created, err := s.Create(ctx, testCaller, req)
	if err != nil {
		t.Fatalf("create = %v, want it created", err)
	}
	wantSameAdvisory(t, resp.Warnings, created.Warnings)
}

// wantSameAdvisory fails unless created carries exactly the
// IMAGE_DRIVER_COMPATIBILITY warnings evaluated carried, with their params:
// the node's driver and what the image asks for.
func wantSameAdvisory(t *testing.T, evaluated, created []messages.Warning) {
	t.Helper()
	pick := func(warnings []messages.Warning) string {
		var out []messages.Warning
		for _, w := range warnings {
			if w.Code == messages.WarningImageDriverCompatibility {
				out = append(out, w)
			}
		}
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	want := pick(evaluated)
	if want == "null" || !strings.Contains(want, `"driver":"550.144.03"`) || !strings.Contains(want, `"driver_requirement":"CUDA driver \u003e= 580"`) {
		t.Fatalf("evaluate advisory = %s, want the node's driver and the requirement", want)
	}
	if got := pick(created); got != want {
		t.Fatalf("create warnings = %s, want the evaluate's %s", got, want)
	}
}

// Automatic multi-node and PD placement runs before the template fills the
// request's image; the driver floor it places by is the named spec's image.
func TestAutomaticPlacementJudgesTheTemplateImage(t *testing.T) {
	s, _, req := driverRig(t, "placement_image", "official")
	if got := s.placementImage(&req); got != cuda13Runner {
		t.Fatalf("template draft: %q, want the spec image %q", got, cuda13Runner)
	}
	req.Image = "registry.example/own:v1"
	if got := s.placementImage(&req); got != "registry.example/own:v1" {
		t.Fatalf("explicit image: %q", got)
	}
	req.Image, req.TemplateSpecName = "", ""
	if got := s.placementImage(&req); got != "" {
		t.Fatalf("unnamed spec: %q, want none (it depends on the hardware)", got)
	}
}

func eligibleReason(resp dto.EvaluateResponse, uuid string) (bool, string) {
	for _, entry := range resp.EligibleNodes {
		if entry.UUID == uuid {
			code := ""
			if len(entry.Reasons) > 0 {
				code = entry.Reasons[0].Code
			}
			return entry.Eligible, code
		}
	}
	return false, "missing"
}

// Evaluate's automatic placement and its node list leave a node below the
// platform image's floor out with its reason, and pick one that meets it.
func TestEvaluateAutomaticPlacementSkipsNodesBelowTheDriverFloor(t *testing.T) {
	ctx := context.Background()
	s, _, req := driverRig(t, "auto_hard", "official", driverNode("old-node", "550.144.03", "12.4"), driverNode("new-node", "580.126.09", "13.0"))
	req.PlacementMode = "auto"
	resp, err := s.Evaluate(ctx, store.DefaultTenantID, dto.EvaluateRequest{DeployRequest: req})
	if err != nil {
		t.Fatal(err)
	}
	if resp.SelectedNode == nil || resp.SelectedNode.UUID != "new-node" {
		t.Fatalf("selected = %+v, want new-node (warnings %+v errors %+v)", resp.SelectedNode, resp.Warnings, resp.Errors)
	}
	if eligible, code := eligibleReason(resp, "old-node"); eligible || code != "image_driver_too_old" {
		t.Fatalf("old-node eligible=%v reason=%q, want image_driver_too_old", eligible, code)
	}

	s, _, req = driverRig(t, "auto_hard_only", "official", driverNode("old-node", "550.144.03", "12.4"))
	req.PlacementMode = "auto"
	if resp, err = s.Evaluate(ctx, store.DefaultTenantID, dto.EvaluateRequest{DeployRequest: req}); err != nil {
		t.Fatal(err)
	}
	if resp.SelectedNode != nil || len(resp.Candidates) != 1 || resp.Candidates[0].Reason.Code != "image_driver_too_old" {
		t.Fatalf("only a 550 node: selected %+v candidates %+v, want no placement and the driver reason", resp.SelectedNode, resp.Candidates)
	}
	// A create that leaves the node to the server answers the same way.
	_, createErr := s.Create(ctx, testCaller, req)
	var refusal *messages.ProductError
	if !errors.As(createErr, &refusal) || refusal.Code() != messages.ErrorAutomaticPlacementUnavailable {
		t.Fatalf("create = %v, want AUTOMATIC_PLACEMENT_UNAVAILABLE", createErr)
	}
	if reasons, _ := refusal.Params()["reasons"].([]string); len(reasons) != 1 || reasons[0] != "image_driver_too_old" {
		t.Fatalf("create reasons = %v", refusal.Params()["reasons"])
	}
}

// A user image falls back to the node below its floor when no node meets it,
// and the preview carries the advisory.
func TestEvaluateAutomaticPlacementFallsBackBelowAUserImageFloor(t *testing.T) {
	ctx := context.Background()
	s, _, req := driverRig(t, "auto_user", "custom", driverNode("old-node", "550.144.03", "12.4"), driverNode("new-node", "580.126.09", "13.0"))
	req.PlacementMode = "auto"
	resp, err := s.Evaluate(ctx, store.DefaultTenantID, dto.EvaluateRequest{DeployRequest: req})
	if err != nil {
		t.Fatal(err)
	}
	if resp.SelectedNode == nil || resp.SelectedNode.UUID != "new-node" {
		t.Fatalf("with a compatible node: selected %+v", resp.SelectedNode)
	}
	s, _, req = driverRig(t, "auto_user_only", "custom", driverNode("old-node", "550.144.03", "12.4"))
	req.PlacementMode = "auto"
	if resp, err = s.Evaluate(ctx, store.DefaultTenantID, dto.EvaluateRequest{DeployRequest: req}); err != nil {
		t.Fatal(err)
	}
	if resp.SelectedNode == nil || resp.SelectedNode.UUID != "old-node" || !hasWarningCode(resp.Warnings, messages.WarningImageDriverCompatibility) {
		t.Fatalf("no compatible node: selected %+v warnings %+v, want old-node with the advisory", resp.SelectedNode, resp.Warnings)
	}
	// A create that leaves the node to the server says so too.
	created, err := s.Create(ctx, testCaller, req)
	if err != nil {
		t.Fatalf("create = %v", err)
	}
	wantSameAdvisory(t, resp.Warnings, created.Warnings)
}
