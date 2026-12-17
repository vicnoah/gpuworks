package credentialrotation

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/store"
	fakehandler "gpuworks.ai/gpuworks/test/fake-engine/handler"
)

// row is one business row of the matrix: what it does before the rotation,
// and what it must still do after it.
type row struct {
	cell   string
	before func(t *testing.T)
	after  func(t *testing.T, r rotation)
}

// A6: /v1/models answers the kept key with what is served, before and after;
// the revoked key's refusal is the rotation's own check.
func (w *world) rowModelsList() row {
	lists := func(t *testing.T, served ...string) {
		status, body := w.gateway(t, w.keptKey, http.MethodGet, "/v1/models", nil)
		if status != http.StatusOK {
			t.Fatalf("/v1/models = %d %s", status, body)
		}
		for _, name := range served {
			if !bytes.Contains(body, []byte(`"id":"`+name+`"`)) {
				t.Fatalf("/v1/models does not list %s: %s", name, body)
			}
		}
	}
	return row{cell: "A6",
		before: func(t *testing.T) { lists(t, "steady") },
		after:  func(t *testing.T, _ rotation) { lists(t, "steady", "c1-rotated") },
	}
}

// A7: a batch submitted from the console runs to completion, and its result
// is readable with an API key of the same user, before and after.
func (w *world) rowBatch() row {
	run := func(t *testing.T, id string) {
		input := fmt.Sprintf(`{"custom_id":%q,"method":"POST","url":"/v1/chat/completions","body":{"model":"steady","messages":[{"role":"user","content":"hello"}]}}`, id) + "\n"
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		_ = form.WriteField("purpose", "batch")
		part, _ := form.CreateFormFile("file", id+".jsonl")
		_, _ = io.WriteString(part, input)
		_ = form.Close()
		req, _ := http.NewRequest(http.MethodPost, w.env.URL()+"/api/v1/batches", &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		resp, err := w.admin.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var created struct {
			ID string `json:"id"`
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated || json.Unmarshal(raw, &created) != nil || created.ID == "" {
			t.Fatalf("console batch = %d %s", resp.StatusCode, raw)
		}
		var batch *store.Batch
		if !w.env.EventuallyNoFail(60*time.Second, func() bool {
			batch, err = w.env.Store().InTenant(store.DefaultTenantID).GetBatch(created.ID)
			return err == nil && batch.Status == store.BatchCompleted
		}) {
			t.Fatalf("batch %s did not complete: %+v %v", created.ID, batch, err)
		}
		if batch.Completed != 1 || batch.Failed != 0 || batch.OutputFileID == "" {
			t.Fatalf("batch %s = %+v", created.ID, batch)
		}
		status, output := w.gateway(t, w.keptKey, http.MethodGet, "/v1/files/"+batch.OutputFileID+"/content", nil)
		if status != http.StatusOK || !bytes.Contains(output, []byte(id)) || !bytes.Contains(output, []byte("steady answer")) {
			t.Fatalf("batch output with the kept key = %d %s", status, output)
		}
	}
	return row{cell: "A7",
		before: func(t *testing.T) { run(t, "batch-before") },
		after:  func(t *testing.T, _ rotation) { run(t, "batch-after") },
	}
}

// C1: deployments made before the rotation — one on the steady node and one
// on the rotated node — keep their instances and containers through it; a
// deployment created afterwards is scheduled onto the rotated node and
// serves; one restarts; one is deleted.
func (w *world) rowDeployments() row {
	var steady, rotated uint
	var steadyBefore, rotatedBefore kept
	return row{cell: "C1",
		before: func(t *testing.T) {
			steady = w.deploy(t, map[string]any{"node_uuid": w.node(steadyNode).UUID, "served_name": "c1-steady"})
			rotated = w.deploy(t, map[string]any{"node_uuid": w.node(rotatedNode).UUID, "served_name": "c1-rotated"})
			steadyBefore, rotatedBefore = w.keep(w.running(t, steady, 1)), w.keep(w.running(t, rotated, 1))
			w.chat(t, w.keptKey, "c1-rotated")
		},
		after: func(t *testing.T, _ rotation) {
			w.stillRunning(t, steady, steadyBefore)
			w.stillRunning(t, rotated, rotatedBefore)
			w.chat(t, w.keptKey, "c1-rotated")
			fresh := w.deploy(t, map[string]any{"node_uuid": w.node(rotatedNode).UUID, "served_name": "c1-after"})
			instances := w.running(t, fresh, 1)
			if instances[0].NodeID != w.nodeRow(t, rotatedNode).ID {
				t.Fatalf("the deployment made after the rotation runs on node %d", instances[0].NodeID)
			}
			w.chat(t, w.keptKey, "c1-after")
			w.call(t, w.admin, http.MethodPost, fmt.Sprintf("/api/v1/deployments/%d/restart", steady), nil, http.StatusOK, http.StatusAccepted)
			w.env.Eventually(t, 60*time.Second, func() bool {
				rows, _ := w.env.Store().InstancesForDeployment(steady)
				for _, inst := range rows {
					if inst.State == "running" && inst.UUID != steadyBefore.instances[0].UUID {
						return true
					}
				}
				return false
			})
			w.chat(t, w.keptKey, "c1-steady")
			w.deleteDeployment(t, fresh)
		},
	}
}

// C2: a deployment scaled before the rotation keeps its replicas, and scales
// up and down afterwards.
func (w *world) rowScale() row {
	var id uint
	var before kept
	scale := func(t *testing.T, n int) {
		w.call(t, w.admin, http.MethodPut, fmt.Sprintf("/api/v1/deployments/%d/replicas", id), map[string]any{"replicas": n}, http.StatusOK)
		w.running(t, id, n)
	}
	return row{cell: "C2",
		before: func(t *testing.T) {
			id = w.deploy(t, map[string]any{"node_uuid": w.node(steadyNode).UUID, "served_name": "c2-scale"})
			w.running(t, id, 1)
			scale(t, 2)
			before = w.keep(w.running(t, id, 2))
		},
		after: func(t *testing.T, _ rotation) {
			w.stillRunning(t, id, before)
			scale(t, 3)
			w.chat(t, w.keptKey, "c2-scale")
			scale(t, 1)
		},
	}
}

// C3: a deployment put to sleep before the rotation is still asleep after
// it, wakes, serves, and sleeps again. It runs on the peer node, which no
// other deployment uses: a sleeping instance lends its card's memory, and a
// replica placed there meanwhile would refuse the wake for its own reason.
func (w *world) rowSleepWake() row {
	var id uint
	var asleep store.Instance
	var asleepStarts int
	level := func(t *testing.T, want int) store.Instance {
		var inst store.Instance
		w.env.Eventually(t, 60*time.Second, func() bool {
			rows := w.running(t, id, 1)
			inst = rows[0]
			return inst.SleepLevel == want
		})
		return inst
	}
	return row{cell: "C3",
		before: func(t *testing.T) {
			id = w.deploy(t, map[string]any{"node_uuid": w.node(peerNode).UUID, "served_name": "c3-sleep", "sleepable": true})
			level(t, 0)
			w.call(t, w.admin, http.MethodPost, fmt.Sprintf("/api/v1/deployments/%d/sleep?level=1", id), nil, http.StatusOK)
			asleep = level(t, 1)
			asleepStarts = w.started(asleep.UUID)
		},
		after: func(t *testing.T, _ rotation) {
			if inst := level(t, 1); inst.UUID != asleep.UUID || w.started(inst.UUID) != asleepStarts {
				t.Fatalf("the sleeping instance is not the one put to sleep: %+v", inst)
			}
			w.call(t, w.admin, http.MethodPost, fmt.Sprintf("/api/v1/deployments/%d/wake", id), nil, http.StatusOK)
			level(t, 0)
			w.chat(t, w.keptKey, "c3-sleep")
			w.call(t, w.admin, http.MethodPost, fmt.Sprintf("/api/v1/deployments/%d/sleep?level=1", id), nil, http.StatusOK)
			level(t, 1)
		},
	}
}

// pdBody is a PD deployment of one prefill and one decode on the PD node.
func (w *world) pdBody(served string, prefill, decode int) map[string]any {
	uuid := w.node(pdNode).UUID
	return map[string]any{"served_name": served, "engine": "vllm", "image": "gpuworks/fake-engine:test",
		"placement": map[string]any{"pd": map[string]any{"mode": "vllm-nixl", "roles": map[string]any{
			"prefill": map[string]any{"units": []any{map[string]any{"node_uuid": uuid, "gpus": []int{prefill}}}},
			"decode":  map[string]any{"units": []any{map[string]any{"node_uuid": uuid, "gpus": []int{decode}}}},
		}}}}
}

// waitPD waits until the PD deployment runs with both roles.
func (w *world) waitPD(t testing.TB, id uint) dto.Deployment {
	t.Helper()
	var last dto.Deployment
	if !w.env.EventuallyNoFail(60*time.Second, func() bool {
		status, raw := send(t, w.admin, http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d", id), nil)
		last = dto.Deployment{}
		if status != http.StatusOK || json.Unmarshal(raw, &last) != nil {
			return false
		}
		return last.PD != nil && last.PD.State == "running" && !last.PD.Short
	}) {
		t.Fatalf("PD deployment %d did not run: %+v", id, last.PD)
	}
	return last
}

// C4: a PD deployment keeps its prefill and decode instances through the
// rotation and serves two-stage; a new PD deployment starts afterwards.
func (w *world) rowPD() row {
	var id uint
	var before kept
	return row{cell: "C4",
		before: func(t *testing.T) {
			id = w.deploy(t, w.pdBody("c4-pd", 0, 1))
			w.waitPD(t, id)
			before = w.keep(w.running(t, id, 2))
			w.chat(t, w.keptKey, "c4-pd")
		},
		after: func(t *testing.T, _ rotation) {
			w.stillRunning(t, id, before)
			w.chat(t, w.keptKey, "c4-pd")
			fresh := w.deploy(t, w.pdBody("c4-pd-after", 2, 3))
			w.waitPD(t, fresh)
			w.chat(t, w.keptKey, "c4-pd-after")
			w.deleteDeployment(t, fresh)
		},
	}
}

func (w *world) distributedBody(served string, port int) map[string]any {
	return map[string]any{"node_uuid": w.node(rank0Node).UUID, "node_uuids": []string{w.node(rank0Node).UUID, w.node(rank1Node).UUID},
		"served_name": served, "engine": "vllm", "image": "gpuworks/fake-engine:test", "nnodes": 2,
		"master_addr": rank0Addr, "master_port": port, "placement": map[string]any{"tp": 1, "pp": 2}}
}

// C5: a two-node deployment keeps both ranks through the rotation and
// serves; a new one starts afterwards.
func (w *world) rowDistributed() row {
	var id uint
	var before kept
	return row{cell: "C5",
		before: func(t *testing.T) {
			id = w.deploy(t, w.distributedBody("c5-dist", 29500))
			before = w.keep(w.running(t, id, 2))
			w.chat(t, w.keptKey, "c5-dist")
		},
		after: func(t *testing.T, _ rotation) {
			w.stillRunning(t, id, before)
			w.chat(t, w.keptKey, "c5-dist")
			fresh := w.deploy(t, w.distributedBody("c5-dist-after", 29600))
			w.running(t, fresh, 2)
			w.chat(t, w.keptKey, "c5-dist-after")
			w.deleteDeployment(t, fresh)
		},
	}
}

// C11: an engine that dies is rebuilt by the controller, before and after.
func (w *world) rowHeal() row {
	var id uint
	heal := func(t *testing.T) {
		dead := w.running(t, id, 1)[0]
		w.node(steadyNode).Driver.Exit(containerName(dead.UUID), 3)
		w.env.Eventually(t, 60*time.Second, func() bool {
			rows, _ := w.env.Store().InstancesForDeployment(id)
			for _, inst := range rows {
				if inst.State == "running" && inst.UUID != dead.UUID {
					return true
				}
			}
			return false
		})
		w.chat(t, w.keptKey, "c11-heal")
	}
	return row{cell: "C11",
		before: func(t *testing.T) {
			id = w.deploy(t, map[string]any{"node_uuid": w.node(steadyNode).UUID, "served_name": "c11-heal"})
			heal(t)
		},
		after: func(t *testing.T, _ rotation) { heal(t) },
	}
}

func containerName(uuid string) string {
	if len(uuid) > 12 {
		uuid = uuid[:12]
	}
	return "gpuworks-" + uuid
}

// K1: a benchmark run from the steady node is in flight across the rotation
// and finishes; afterwards a run the server sends against the deployment on
// the rotated node fetches that node's tokenizer over its data lane and
// finishes too. The run from the steady node reads the tokenizer in that
// node's own copy of the model: a node cannot read one the server keeps
// (BENCHMARK_TOKENIZER_NOT_ON_NODE). A fetched tokenizer is named by its
// content and answered as artifact:// (ADR 0120 decision 2.1), so the run
// after names the rotated node's file by the digest of its bytes.
func (w *world) rowBenchmark() row {
	var inflight uint
	engine := newHTTPServer(w.t, fakehandler.New(fakehandler.Options{Model: "bench-model", ResponseText: "ab", PromptTokens: 4, CompletionTokens: 2,
		TTFTDelay: 50 * time.Millisecond}))
	tokenizer := func(t *testing.T, node string) string {
		files, err := w.env.Store().ModelFilesForModel(w.model.ID)
		if err != nil {
			t.Fatal(err)
		}
		id := w.nodeRow(t, node).ID
		for _, f := range files {
			if f.NodeID == id {
				return filepath.Join(f.Path, "tokenizer.json")
			}
		}
		t.Fatalf("the %s node has no copy of the model", node)
		return ""
	}
	return row{cell: "K1",
		before: func(t *testing.T) {
			var created struct {
				ID uint `json:"id"`
			}
			decode(t, w.call(t, w.admin, http.MethodPost, "/api/v1/benchmarks", map[string]any{
				"name": "across the rotation", "target_kind": "external", "base_url": engine.URL, "model": "bench-model",
				"load_origin": w.node(steadyNode).UUID, "tokenizer_source": "upload", "tokenizer_ref": tokenizer(t, steadyNode),
				"dataset": map[string]any{"kind": "random", "input_tokens": 4, "output_tokens": 2}, "mode": "grid",
				"search": map[string]any{"concurrency": []int{1}, "isl": []int{4}, "osl": []int{2}, "requests_per_point_multiplier": 600},
			}, http.StatusAccepted), &created)
			inflight = created.ID
			w.env.Eventually(t, 30*time.Second, func() bool {
				run, _ := w.env.Store().GetBenchmarkRun(inflight)
				return run != nil && run.State == "running"
			})
		},
		after: func(t *testing.T, r rotation) {
			if run := w.benchmarkDone(t, inflight); run.EndedAt == nil || !run.EndedAt.After(r.done) {
				t.Fatalf("the in-flight benchmark finished before the rotation was over: %+v", run)
			}
			serving, err := w.env.Store().DeploymentsByServedName(store.DefaultTenantID, "c1-rotated")
			if err != nil || len(serving) == 0 {
				t.Fatalf("no active deployment serves c1-rotated: %v", err)
			}
			deployment := &serving[0]
			var created struct {
				ID uint `json:"id"`
			}
			decode(t, w.call(t, w.admin, http.MethodPost, "/api/v1/benchmarks", map[string]any{
				"name": "after the rotation", "target_kind": "instance", "deployment_id": deployment.ID, "load_origin": "server",
				"tokenizer_source": "auto", "dataset": map[string]any{"kind": "random", "input_tokens": 4, "output_tokens": 2}, "mode": "grid",
				"search": map[string]any{"concurrency": []int{1}, "isl": []int{4}, "osl": []int{2}, "requests_per_point_multiplier": 2},
			}, http.StatusAccepted), &created)
			raw, err := os.ReadFile(tokenizer(t, rotatedNode))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(raw)
			want := "engine:artifact://tokenizer-" + hex.EncodeToString(sum[:])[:16] + ".json"
			run := w.benchmarkDone(t, created.ID)
			if run.TokenizerRef != want {
				t.Fatalf("the run did not fetch the rotated node's tokenizer: %q, want %q", run.TokenizerRef, want)
			}
		},
	}
}

// I3: placement evaluation and the model fit estimate answer, before and
// after, and the evaluation still sees the rotated node.
func (w *world) rowEstimate() row {
	check := func(t *testing.T) {
		var preview dto.EvaluateResponse
		decode(t, w.call(t, w.admin, http.MethodPost, "/api/v1/evaluate", map[string]any{"model_id": w.model.ID, "node_uuid": w.node(rotatedNode).UUID,
			"served_name": "i3-preview", "quick_params": map[string]any{"max_model_len": 512}}, http.StatusOK), &preview)
		if !preview.OK {
			t.Fatalf("evaluation on the rotated node refused: %+v", preview)
		}
		raw := w.call(t, w.admin, http.MethodGet, fmt.Sprintf("/api/v1/ai/models/%d/fit", w.model.ID), nil, http.StatusOK)
		if !json.Valid(raw) || len(raw) < 3 {
			t.Fatalf("model fit = %s", raw)
		}
	}
	return row{cell: "I3", before: check, after: func(t *testing.T, _ rotation) { check(t) }}
}

// benchmarkDone waits for a benchmark run to end and fails t unless it
// finished.
func (w *world) benchmarkDone(t testing.TB, id uint) *store.BenchmarkRun {
	t.Helper()
	var run *store.BenchmarkRun
	if !w.env.EventuallyNoFail(90*time.Second, func() bool {
		run, _ = w.env.Store().GetBenchmarkRun(id)
		return run != nil && (run.State == "done" || run.State == "failed" || run.State == "canceled")
	}) || run.State != "done" {
		t.Fatalf("benchmark %d did not finish: %+v", id, run)
	}
	return run
}
