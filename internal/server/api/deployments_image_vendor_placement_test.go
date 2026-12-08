package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/nodelabel"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Automatic placement takes the vendor of the image a request names, when
// the catalog says which vendor it is for (ADR 0019, 2026-12-04 amendment;
// GWKS-709). The commands that run these tests:
//
// go test ./internal/server/api -run 'TestAutomaticPlacement.*ImageVendor|TestManualPlacementOfAnotherVendorsImageStillOnlyWarns'

const (
	dtkImage  = "gpuworks/gpuworks-runner:dtk26.04-vllm0.18.1-r2"
	cudaImage = "vllm/vllm-openai:v0.25.1"
)

// vendorNode registers an online node of vendor with cards like card, on
// the management network at ip.
func vendorNode(t *testing.T, st *store.Store, uuid, vendor, framework, card string, cards int, ip string) {
	t.Helper()
	if _, err := st.RegisterNode(uuid, store.HashToken("token"), uuid); err != nil {
		t.Fatal(err)
	}
	gpus := make([]proto.GPUInfo, 0, cards)
	for index := 0; index < cards; index++ {
		gpus = append(gpus, proto.GPUInfo{Index: index, Name: card, Vendor: vendor, ArchID: card, MemoryTotalBytes: 64 << 30, Healthy: true})
	}
	if err := st.UpdateNodeStatus(uuid, proto.NodeStatus{
		Sys:     proto.SysInfo{Hostname: uuid, Arch: "amd64", GPUVendor: vendor, Framework: framework, RuntimeDriver: "docker"},
		Network: testManagement(ip), GPUs: gpus,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetNodeState(uuid, store.NodeStateOnline); err != nil {
		t.Fatal(err)
	}
}

// catalogImage registers ref in the image catalog as an official image of
// framework.
func catalogImage(t *testing.T, st *store.Store, ref, framework, version string) {
	t.Helper()
	if _, err := st.UpsertImage(&store.Image{Engine: "vllm", Framework: framework, FrameworkVersion: version, Arch: "amd64", ImageRef: ref, Source: "official", Enabled: true}); err != nil {
		t.Fatal(err)
	}
}

// newHygonPPURig is two PPU nodes and two Hygon nodes, two free cards each,
// with the PPU nodes first: before the image's vendor narrowed the pool, an
// automatic placement took a PPU node for a Hygon image. The DTK image is in
// the catalog.
func newHygonPPURig(t *testing.T) *autoRig {
	t.Helper()
	r := newAutoRig(t, 0)
	vendorNode(t, r.st, "ppu-1", "ppu", "hggc", "PPU ZW810E", 2, "10.0.0.11")
	vendorNode(t, r.st, "ppu-2", "ppu", "hggc", "PPU ZW810E", 2, "10.0.0.12")
	vendorNode(t, r.st, "hy-1", "hygon", "dtk", "K100_AI", 2, "10.0.0.13")
	vendorNode(t, r.st, "hy-2", "hygon", "dtk", "K100_AI", 2, "10.0.0.14")
	catalogImage(t, r.st, dtkImage, "dtk", "26.04")
	return r
}

func (r *autoRig) singleBody(name, image, extra string) string {
	return fmt.Sprintf(`{"name":%q,"served_name":%q,"model_id":%d,"engine":"vllm","image":%q,"placement_mode":"auto","placement":{"tp":1},"quick_params":{"max_model_len":4096}%s}`, name, name, r.modelID, image, extra)
}

func warnsWith(warnings []messages.Warning, code string) bool {
	return slices.ContainsFunc(warnings, func(w messages.Warning) bool { return w.Code == code })
}

// An automatic single-node request that names a Hygon image is evaluated and
// placed on Hygon nodes only: the PPU nodes are not eligible, for the vendor,
// the create lands on a Hygon node with the vendor stated from the start, and
// the controller's pool for the deployment's next replicas (the candidates
// read) holds no PPU node.
func TestAutomaticPlacementTakesTheExplicitImageVendor(t *testing.T) {
	r := newHygonPPURig(t)

	status, raw, resp := autoEvaluate(t, r, r.singleBody("hy-eval", dtkImage, ""))
	if status != http.StatusOK || !resp.OK || resp.SelectedNode == nil || !strings.HasPrefix(resp.SelectedNode.UUID, "hy-") {
		t.Fatalf("evaluate = %d ok %v selected %+v errors %s", status, resp.OK, resp.SelectedNode, raw["errors"])
	}
	if warnsWith(resp.Warnings, messages.WarningImageOverrideIncompatible) {
		t.Fatalf("evaluate warns %v: the image is placed on its own vendor's node", resp.Warnings)
	}
	for _, node := range resp.EligibleNodes {
		ppu := strings.HasPrefix(node.UUID, "ppu-")
		mismatch := slices.ContainsFunc(node.Reasons, func(reason dto.ScheduleReason) bool { return reason.Code == "vendor_mismatch" })
		if node.Eligible == ppu || mismatch != ppu {
			t.Fatalf("eligible node %s = eligible %v reasons %+v, want only the Hygon nodes eligible and the PPU nodes refused for the vendor", node.UUID, node.Eligible, node.Reasons)
		}
	}

	out := r.mustCreate(t, r.singleBody("hy-create", dtkImage, ""))
	if !strings.HasPrefix(out.NodeUUID, "hy-") || !slices.Equal(out.NodeRequirements["gpuworks.ai/vendor"], []string{"hygon"}) {
		t.Fatalf("create = node %s requirements %v, want a Hygon node and the hygon vendor", out.NodeUUID, out.NodeRequirements)
	}
	if warnsWith(out.Warnings, messages.WarningImageOverrideIncompatible) {
		t.Fatalf("create warns %v", out.Warnings)
	}

	rec := r.do(r.session, http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/candidates", out.ID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("candidates = %d %s", rec.Code, rec.Body)
	}
	var pool dto.DeploymentCandidates
	if err := json.Unmarshal(rec.Body.Bytes(), &pool); err != nil {
		t.Fatal(err)
	}
	for _, item := range pool.Items {
		if strings.HasPrefix(item.UUID, "ppu-") == (item.Status != "unmet") {
			t.Fatalf("pool node %s = %s (%s), want only the PPU nodes unmet", item.UUID, item.Status, item.Detail)
		}
	}
	if pool.UnmetByKey["gpuworks.ai/vendor"] != 2 {
		t.Fatalf("unmet by key = %v, want both PPU nodes unmet for the vendor", pool.UnmetByKey)
	}
}

// There is no fallback to another vendor: with the Hygon nodes out of the
// pool the request states, the evaluation is not ok and the create is
// refused, rather than placed on a PPU node.
func TestAutomaticPlacementOfAnImageVendorHasNoFallback(t *testing.T) {
	r := newHygonPPURig(t)
	for _, uuid := range []string{"ppu-1", "ppu-2"} {
		if _, err := r.st.SetNodeLabels(uuid, map[string]string{"pool": "ppu"}); err != nil {
			t.Fatal(err)
		}
	}
	body := r.singleBody("hy-nowhere", dtkImage, `,"node_requirements":{"pool":["ppu"]}`)
	if status, _, resp := autoEvaluate(t, r, body); status != http.StatusOK || resp.OK {
		t.Fatalf("evaluate = %d ok %v selected %+v, want not ok", status, resp.OK, resp.SelectedNode)
	}
	if rec, out := r.create(t, body); rec.Code < 400 || rec.Code >= 500 {
		t.Fatalf("create = %d on %s, want refused", rec.Code, out.NodeUUID)
	}
	if n := r.deployments(t); n != 0 {
		t.Fatalf("a refused create stored %d deployments", n)
	}
}

// A request that states a vendor the image is not for is refused under
// automatic placement, by target_vendor or by node_requirements alike, with
// both vendors in the detail; one that states the image's own vendor is fine.
func TestAutomaticPlacementRefusesAVendorThatConflictsWithTheImageVendor(t *testing.T) {
	r := newHygonPPURig(t)
	for _, tc := range []struct{ name, extra string }{
		{"target_vendor", `,"target_vendor":"ppu"`},
		{"node_requirements", `,"node_requirements":{"gpuworks.ai/vendor":["ppu"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := r.singleBody("conflict", dtkImage, tc.extra)
			status, raw, resp := autoEvaluate(t, r, body)
			errs := fieldErrorsOf(t, raw)
			if status != http.StatusOK || resp.OK || !slices.ContainsFunc(errs, func(e dto.FieldError) bool {
				detail, _ := e.Params["detail"].(string)
				return e.Field == "node_requirements" && e.Code == messages.ErrorNodeRequirementsInvalid && strings.Contains(detail, "hygon") && strings.Contains(detail, "ppu")
			}) {
				t.Fatalf("evaluate = %d ok %v errors %+v, want NODE_REQUIREMENTS_INVALID on node_requirements naming hygon and ppu", status, resp.OK, errs)
			}
			rec, _ := r.create(t, body)
			code, params := errorBody(t, rec.Body.String())
			detail, _ := params["detail"].(string)
			if rec.Code != http.StatusBadRequest || code != messages.ErrorNodeRequirementsInvalid || !strings.Contains(detail, "hygon") || !strings.Contains(detail, "ppu") {
				t.Fatalf("create = %d %s, want 400 NODE_REQUIREMENTS_INVALID naming hygon and ppu", rec.Code, rec.Body)
			}
		})
	}
	if n := r.deployments(t); n != 0 {
		t.Fatalf("refused creates stored %d deployments", n)
	}
	agreed := r.mustCreate(t, r.singleBody("agreed", dtkImage, `,"target_vendor":"hygon"`))
	if !strings.HasPrefix(agreed.NodeUUID, "hy-") {
		t.Fatalf("a request stating the image's vendor = node %s", agreed.NodeUUID)
	}
}

// A node the deployer picks is their choice: another vendor's image on it
// still only warns (ADR 0019 decision 4), and an image the catalog does not
// know implies no vendor.
func TestManualPlacementOfAnotherVendorsImageStillOnlyWarns(t *testing.T) {
	r := newHygonPPURig(t)
	manual := strings.Replace(r.singleBody("manual", dtkImage, `,"node_uuid":"ppu-1"`), `"placement_mode":"auto",`, "", 1)
	out := r.mustCreate(t, manual)
	if out.NodeUUID != "ppu-1" || !warnsWith(out.Warnings, messages.WarningImageOverrideIncompatible) {
		t.Fatalf("manual create = node %s warnings %v, want ppu-1 with IMAGE_OVERRIDE_INCOMPATIBLE", out.NodeUUID, out.Warnings)
	}
	unknown := r.mustCreate(t, r.singleBody("unknown", "registry.example/private:v1", `,"target_vendor":"ppu"`))
	if !strings.HasPrefix(unknown.NodeUUID, "ppu-") {
		t.Fatalf("an image outside the catalog = node %s, want the stated vendor's node", unknown.NodeUUID)
	}
}

// newCUDAPPURig is three one-card PPU nodes and two two-card NVIDIA nodes on
// one network: the PPU nodes are the larger group with the fewest free cards,
// so they were the first pick of an automatic multi-node or PD request for a
// CUDA image before its vendor narrowed the pool.
func newCUDAPPURig(t *testing.T) *autoRig {
	t.Helper()
	r := newAutoRig(t, 0)
	vendorNode(t, r.st, "ppu-1", "ppu", "hggc", "PPU ZW810E", 1, "10.0.0.11")
	vendorNode(t, r.st, "ppu-2", "ppu", "hggc", "PPU ZW810E", 1, "10.0.0.12")
	vendorNode(t, r.st, "ppu-3", "ppu", "hggc", "PPU ZW810E", 1, "10.0.0.13")
	for i := 1; i <= 2; i++ {
		uuid := fmt.Sprintf("au-%d", i)
		launchConfigNode(t, r.st, uuid)
		if err := r.st.UpdateNodeStatus(uuid, nodeStatusTwoGPUs(uuid, i)); err != nil {
			t.Fatal(err)
		}
		if err := r.st.SetNodeState(uuid, store.NodeStateOnline); err != nil {
			t.Fatal(err)
		}
	}
	catalogImage(t, r.st, cudaImage, "cuda", "12.8")
	return r
}

// The ranks of an automatic multi-node request and the units of an automatic
// PD request are picked from the image's vendor too: they read the same
// requirements as a single-node pool.
func TestAutomaticMultiNodeAndPDPlacementTakeTheExplicitImageVendor(t *testing.T) {
	r := newCUDAPPURig(t)
	nvidiaOnly := func(nodes []string) bool {
		return len(nodes) > 0 && !slices.ContainsFunc(nodes, func(uuid string) bool { return !strings.HasPrefix(uuid, "au-") })
	}

	multi := r.mustCreate(t, r.multiBody("multi", ""))
	if !nvidiaOnly(multi.NodeUUIDs) || !slices.Equal(r.storedRequirements(t, multi.ID)["gpuworks.ai/vendor"], []string{"nvidia"}) {
		t.Fatalf("multi-node = nodes %v requirements %v, want NVIDIA nodes and the nvidia vendor", multi.NodeUUIDs, r.storedRequirements(t, multi.ID))
	}

	pd := r.mustCreate(t, r.pdAutoBody("pd", `{}`, `{}`, ""))
	picked := append(pdNodes(t, pd, "prefill"), pdNodes(t, pd, "decode")...)
	if !nvidiaOnly(picked) {
		t.Fatalf("PD units on %v, want NVIDIA nodes", picked)
	}
}

func (r *autoRig) storedRequirements(t *testing.T, id uint) nodelabel.Requirements {
	t.Helper()
	reqs, err := r.st.DeploymentRequirements(id)
	if err != nil {
		t.Fatal(err)
	}
	return reqs
}

// A request is automatic by its placement mode, however few nodes its node
// requirements leave: narrowed to one Hygon node it is placed there; narrowed
// to one PPU node it has no node to be placed on - the evaluation is not ok,
// with the node refused for the vendor, and the create is refused - rather
// than running the Hygon image on the PPU node; and a requirement that also
// states the PPU vendor is refused for the conflict.
func TestAutomaticPlacementNarrowedToOneNodeStillTakesTheImageVendor(t *testing.T) {
	r := newHygonPPURig(t)

	onHygon := r.mustCreate(t, r.singleBody("one-hygon", dtkImage, `,"node_requirements":{"gpuworks.ai/node":["hy-2"]}`))
	if onHygon.NodeUUID != "hy-2" {
		t.Fatalf("narrowed to hy-2 = node %s", onHygon.NodeUUID)
	}

	onPPU := r.singleBody("one-ppu", dtkImage, `,"node_requirements":{"gpuworks.ai/node":["ppu-1"]}`)
	status, raw, resp := autoEvaluate(t, r, onPPU)
	if status != http.StatusOK || resp.OK {
		t.Fatalf("narrowed to ppu-1: evaluate = %d ok %v selected %+v, want not ok", status, resp.OK, resp.SelectedNode)
	}
	refused := false
	for _, node := range resp.EligibleNodes {
		if node.UUID == "ppu-1" {
			refused = !node.Eligible && slices.ContainsFunc(node.Reasons, func(reason dto.ScheduleReason) bool { return reason.Code == "vendor_mismatch" })
		}
	}
	if !refused {
		t.Fatalf("narrowed to ppu-1: eligible nodes %+v errors %s, want ppu-1 refused for the vendor", resp.EligibleNodes, raw["errors"])
	}
	if rec, out := r.create(t, onPPU); rec.Code < 400 || rec.Code >= 500 {
		t.Fatalf("narrowed to ppu-1: create = %d on %s, want refused", rec.Code, out.NodeUUID)
	}

	conflict := r.singleBody("one-ppu-vendor", dtkImage, `,"node_requirements":{"gpuworks.ai/node":["ppu-1"],"gpuworks.ai/vendor":["ppu"]}`)
	rec, _ := r.create(t, conflict)
	if code, _ := errorBody(t, rec.Body.String()); rec.Code != http.StatusBadRequest || code != messages.ErrorNodeRequirementsInvalid {
		t.Fatalf("narrowed to ppu-1 with the ppu vendor: create = %d %s, want 400 NODE_REQUIREMENTS_INVALID", rec.Code, rec.Body)
	}
	if n := r.deployments(t); n != 1 {
		t.Fatalf("deployments = %d, want only the one on hy-2", n)
	}
}

// editImage submits the deployment's draft with its image replaced, through
// the router, as the form does; preview evaluates the same draft first.
func (r *autoRig) editImage(t *testing.T, id uint, image string) (*httptest.ResponseRecorder, map[string]json.RawMessage, dto.EvaluateResponse) {
	t.Helper()
	rec := r.do(r.session, http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/draft", id), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("draft = %d %s", rec.Code, rec.Body)
	}
	var draft dto.DeploymentDraft
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil {
		t.Fatal(err)
	}
	edit := draft.Deployment
	edit.Image = image
	preview, err := json.Marshal(dto.EvaluateRequest{DeployRequest: edit, DeploymentID: id})
	if err != nil {
		t.Fatal(err)
	}
	_, raw, resp := autoEvaluate(t, r, string(preview))
	body, err := json.Marshal(dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision})
	if err != nil {
		t.Fatal(err)
	}
	return r.do(r.session, http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d", id), string(body)), raw, resp
}

// An edit that gives an automatic deployment a new image is judged as a
// create: an image of another vendor than the one the deployment stored is
// refused, in the preview and the edit alike, and one of the same vendor is
// taken.
func TestEditingTheImageOfAnAutomaticDeploymentKeepsItsVendor(t *testing.T) {
	r := newHygonPPURig(t)
	catalogImage(t, r.st, cudaImage, "cuda", "12.8")
	const dtkNext = "gpuworks/gpuworks-runner:dtk26.04-vllm0.18.1-r3"
	catalogImage(t, r.st, dtkNext, "dtk", "26.04")
	dep := r.mustCreate(t, r.singleBody("hy-edit", dtkImage, ""))

	rec, raw, preview := r.editImage(t, dep.ID, cudaImage)
	if preview.OK || !slices.ContainsFunc(fieldErrorsOf(t, raw), func(e dto.FieldError) bool { return e.Code == messages.ErrorNodeRequirementsInvalid }) {
		t.Fatalf("preview of a CUDA image = ok %v errors %s, want NODE_REQUIREMENTS_INVALID", preview.OK, raw["errors"])
	}
	code, params := errorBody(t, rec.Body.String())
	detail, _ := params["detail"].(string)
	if rec.Code != http.StatusBadRequest || code != messages.ErrorNodeRequirementsInvalid || !strings.Contains(detail, "nvidia") || !strings.Contains(detail, "hygon") {
		t.Fatalf("edit to a CUDA image = %d %s, want 400 NODE_REQUIREMENTS_INVALID naming nvidia and hygon", rec.Code, rec.Body)
	}
	if row := r.storedDeployment(t, dep.ID); row.Image != dtkImage {
		t.Fatalf("a refused edit stored image %s", row.Image)
	}

	if rec, raw, preview := r.editImage(t, dep.ID, dtkNext); rec.Code != http.StatusOK || !preview.OK {
		t.Fatalf("edit to another DTK image = %d %s, preview ok %v errors %s", rec.Code, rec.Body, preview.OK, raw["errors"])
	}
	if row := r.storedDeployment(t, dep.ID); row.Image != dtkNext {
		t.Fatalf("stored image = %s, want %s", row.Image, dtkNext)
	}
}

// A deployment stored before its vendor was written at create - an automatic
// one with no vendor requirement, running a Hygon image on a PPU node - keeps
// running as it was placed: nothing that reads it judges its image's vendor.
// Its pool still offers the PPU nodes, an edit that keeps the image is taken
// and stores no vendor, and only an edit that changes the image settles one.
func TestADeploymentStoredWithoutAVendorKeepsItsPlacement(t *testing.T) {
	r := newHygonPPURig(t)
	const dtkNext = "gpuworks/gpuworks-runner:dtk26.04-vllm0.18.1-r3"
	catalogImage(t, r.st, dtkNext, "dtk", "26.04")
	dep := r.mustCreate(t, strings.Replace(r.singleBody("legacy", dtkImage, `,"node_uuid":"ppu-1"`), `"placement_mode":"auto",`, "", 1))
	// As stored before: automatic, no vendor.
	if err := r.st.SetDeploymentRequirements(dep.ID, nodelabel.Requirements{}, store.PlacementSpread); err != nil {
		t.Fatal(err)
	}
	node, err := r.st.NodeByUUID("ppu-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.CreateInstance(&store.Instance{UUID: "legacy-1", DeploymentID: dep.ID, NodeID: node.ID, State: proto.InstRunning, GPUIndexes: "[0]"}); err != nil {
		t.Fatal(err)
	}

	rec := r.do(r.session, http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/candidates", dep.ID), "")
	var pool dto.DeploymentCandidates
	if err := json.Unmarshal(rec.Body.Bytes(), &pool); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("candidates = %d %s", rec.Code, rec.Body)
	}
	for _, item := range pool.Items {
		if item.Status == "unmet" {
			t.Fatalf("pool node %s unmet (%s): a deployment that stored no vendor is not judged by its image", item.UUID, item.Detail)
		}
	}

	rec = r.do(r.session, http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/draft", dep.ID), "")
	var draft dto.DeploymentDraft
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("draft = %d %s", rec.Code, rec.Body)
	}
	if draft.Deployment.PlacementMode != "auto" {
		t.Fatalf("draft placement mode = %q, want auto", draft.Deployment.PlacementMode)
	}
	edit := draft.Deployment
	edit.Replicas = 2
	body, _ := json.Marshal(dto.DeploymentEditRequest{Deployment: edit, BaseRevision: draft.Revision})
	if rec := r.do(r.session, http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d", dep.ID), string(body)); rec.Code != http.StatusOK {
		t.Fatalf("edit of the replica count = %d %s", rec.Code, rec.Body)
	}
	if reqs := r.storedRequirements(t, dep.ID); len(reqs["gpuworks.ai/vendor"]) != 0 {
		t.Fatalf("an edit that kept the image stored the vendor: %v", reqs)
	}

	if rec, _, _ := r.editImage(t, dep.ID, dtkNext); rec.Code != http.StatusOK {
		t.Fatalf("edit to another DTK image = %d %s", rec.Code, rec.Body)
	}
	if reqs := r.storedRequirements(t, dep.ID); !slices.Equal(reqs["gpuworks.ai/vendor"], []string{"hygon"}) {
		t.Fatalf("requirements after a new image = %v, want the hygon vendor", reqs)
	}
}

// A deployment the node write-back left with another vendor than its image's
// (an automatic one created before the amendment, a Hygon image on a PPU
// node, stored with the ppu vendor) cannot take a new Hygon image by an edit:
// the stored vendor is the edit's, and the edit is refused naming both, so
// the deployer recreates it or places it by hand.
func TestEditingTheImageOfADeploymentTheWriteBackGaveAnotherVendorIsRefused(t *testing.T) {
	r := newHygonPPURig(t)
	const dtkNext = "gpuworks/gpuworks-runner:dtk26.04-vllm0.18.1-r3"
	catalogImage(t, r.st, dtkNext, "dtk", "26.04")
	dep := r.mustCreate(t, strings.Replace(r.singleBody("written-back", dtkImage, `,"node_uuid":"ppu-1"`), `"placement_mode":"auto",`, "", 1))
	// As the write-back stored it: automatic, vendor ppu.
	if err := r.st.SetDeploymentRequirements(dep.ID, nodelabel.Requirements{"gpuworks.ai/vendor": {"ppu"}}, store.PlacementSpread); err != nil {
		t.Fatal(err)
	}

	rec, raw, preview := r.editImage(t, dep.ID, dtkNext)
	if preview.OK || !slices.ContainsFunc(fieldErrorsOf(t, raw), func(e dto.FieldError) bool { return e.Code == messages.ErrorNodeRequirementsInvalid }) {
		t.Fatalf("preview = ok %v errors %s, want NODE_REQUIREMENTS_INVALID", preview.OK, raw["errors"])
	}
	code, params := errorBody(t, rec.Body.String())
	detail, _ := params["detail"].(string)
	if rec.Code != http.StatusBadRequest || code != messages.ErrorNodeRequirementsInvalid || !strings.Contains(detail, "hygon") || !strings.Contains(detail, "ppu") {
		t.Fatalf("edit = %d %s, want 400 NODE_REQUIREMENTS_INVALID naming hygon and ppu", rec.Code, rec.Body)
	}
	if row := r.storedDeployment(t, dep.ID); row.Image != dtkImage {
		t.Fatalf("a refused edit stored image %s", row.Image)
	}
	if reqs := r.storedRequirements(t, dep.ID); !slices.Equal(reqs["gpuworks.ai/vendor"], []string{"ppu"}) {
		t.Fatalf("requirements after a refused edit = %v", reqs)
	}
}
