package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

const editFloorRunner = "gpuworks/gpuworks-runner:cuda13.0-vllm0.30.0-r4"

// driverFloorNodes is twoNodesFixture with a 580 driver on two-card, a 550
// driver on one-card, and the platform's CUDA 13 runner in the catalog.
func driverFloorNodes(t *testing.T) (*apiHandlers, *store.Store, uint) {
	t.Helper()
	h, st, modelID := twoNodesFixture(t)
	for uuid, driver := range map[string]string{"two-card": "580.126.09", "one-card": "550.144.03"} {
		if err := st.DB().Model(&store.Node{}).Where("uuid = ?", uuid).Update("gpu_driver", driver).Error; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.UpsertImage(&store.Image{Engine: "vllm", EngineVersion: "0.30.0", Framework: "cuda", FrameworkVersion: "13.0", Arch: "multi",
		ImageRef: editFloorRunner, Source: "official", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	return h, st, modelID
}

const driverTooOldOnOneCard = `"code":"IMAGE_DRIVER_TOO_OLD"`

// An edit is judged as a create is (ADR 0019, 2026-12-02 amendment): moving a
// deployment of the platform's CUDA 13 runner onto a 550 node, or switching a
// deployment on that node to the runner, is refused with the node's driver
// and the floor, and nothing is stored.
func TestEditOntoANodeBelowTheDriverFloorIsRefused(t *testing.T) {
	h, st, modelID := driverFloorNodes(t)
	code, resp := createOnTwoCards(t, h, fmt.Sprintf(`{"name":"runner","model_id":%d,"engine":"vllm","node_uuid":"two-card","image":%q,"placement":{"tp":1},"quick_params":{}}`, modelID, editFloorRunner))
	if code != http.StatusCreated {
		t.Fatalf("create on the 580 node = %d %s", code, resp)
	}
	dep := createdDeployment(t, resp)
	status, body := putEdit(t, h, dep.ID, editBody(t, h, dep.ID, `"node_uuid":"two-card"`, `"node_uuid":"one-card"`), false)
	if status != http.StatusBadRequest || !strings.Contains(body, driverTooOldOnOneCard) || !strings.Contains(body, `"driver":"550.144.03"`) || !strings.Contains(body, `"node":"one-card"`) || !strings.Contains(body, `"minimum_driver":580`) {
		t.Fatalf("move onto the 550 node = %d %s", status, body)
	}
	if row, err := st.GetDeployment(dep.ID); err != nil || row.NodeID == 0 {
		t.Fatalf("stored = %+v, %v", row, err)
	} else if node, _ := st.NodeWithGPUs("two-card"); row.NodeID != node.ID {
		t.Fatalf("a refused edit moved the deployment to node %d", row.NodeID)
	}

	code, resp = createOnTwoCards(t, h, fmt.Sprintf(`{"name":"own","served_name":"own","model_id":%d,"engine":"vllm","node_uuid":"one-card","image":"example/engine:test","placement":{"tp":1},"quick_params":{}}`, modelID))
	if code != http.StatusCreated {
		t.Fatalf("create on the 550 node = %d %s", code, resp)
	}
	own := createdDeployment(t, resp)
	status, body = putEdit(t, h, own.ID, editBody(t, h, own.ID, `"image":"example/engine:test"`, fmt.Sprintf(`"image":%q`, editFloorRunner)), false)
	if status != http.StatusBadRequest || !strings.Contains(body, driverTooOldOnOneCard) {
		t.Fatalf("switch to the runner on the 550 node = %d %s", status, body)
	}
}

func createdDeployment(t *testing.T, resp string) dto.Deployment {
	t.Helper()
	var dep dto.Deployment
	if err := json.Unmarshal([]byte(resp), &dep); err != nil {
		t.Fatal(err)
	}
	return dep
}
