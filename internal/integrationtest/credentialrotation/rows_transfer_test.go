package credentialrotation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	agentslurm "gpuworks.ai/gpuworks/internal/agent/slurm"
	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// B5: a Slurm node enrolled before the rotation keeps reporting with its own
// token, and a Slurm and a Kubernetes node enroll afterwards with the entries'
// enrollment tokens.
func (w *world) rowClusters() row {
	var entry *store.SlurmCluster
	var slurmNode agentslurm.Identity
	var reporter *agentslurm.Reporter
	var kubeToken string
	var mu sync.Mutex
	cluster := "gpu0|idle|gpu:2|none\n"
	ctx := context.Background()
	kubeEnroll := func(t *testing.T, node string) {
		tok, _ := json.Marshal(kubeToken)
		var out struct {
			NodeUUID  string `json:"node_uuid"`
			NodeToken string `json:"node_token"`
		}
		decode(t, w.call(t, w.as(""), http.MethodPost, "/api/v1/kube/enroll", `{"token":`+string(tok)+`,"cluster_uid":"uid-a","node_name":"`+node+`"}`, http.StatusOK), &out)
		if out.NodeUUID == "" || out.NodeToken == "" {
			t.Fatalf("kube enroll of %s = %+v", node, out)
		}
	}
	return row{cell: "B5",
		before: func(t *testing.T) {
			var err error
			entry, err = w.env.Store().CreateSlurmCluster(store.SlurmCluster{Name: "lab", ServerURL: w.env.URL(), RunAs: store.SlurmDefaultRunAs,
				InstallDir: store.SlurmDefaultInstallDir, ScriptDir: store.SlurmDefaultScriptDir})
			if err != nil {
				t.Fatal(err)
			}
			slurmNode, err = agentslurm.Enroll(ctx, nil, w.env.URL(), entry.Token, "labcluster", "gpu0", w.t.TempDir(), false)
			if err != nil {
				t.Fatalf("slurm enroll: %v", err)
			}
			reporter = &agentslurm.Reporter{Server: w.env.URL(), Token: func() string { return slurmNode.NodeToken }, Command: func(_ context.Context, name string, _ ...string) ([]byte, error) {
				mu.Lock()
				defer mu.Unlock()
				if name != "sinfo" {
					return nil, fmt.Errorf("%s: command not found", name)
				}
				return []byte(cluster), nil
			}, HTTP: &http.Client{Timeout: 30 * time.Second}, Apply: func(agentslurm.Settings) {}}
			if err := reporter.Once(ctx); err != nil {
				t.Fatalf("slurm report: %v", err)
			}
			if names, err := w.env.Store().SlurmGPUNodeNames(entry.ID); err != nil || !reflect.DeepEqual(names, []string{"gpu0"}) {
				t.Fatalf("slurm GPU nodes = %v, %v", names, err)
			}
			raw := w.call(t, w.admin, http.MethodPost, "/api/v1/kube/clusters", `{"name":"prod","server_url":"https://gw.example:8800/","agent_image":"reg.example/gpuworks-agent:v1"}`, http.StatusCreated)
			const prefix = "kubectl apply -f 'https://gw.example:8800/kube/manifest.yaml?token="
			apply := jsonField(t, raw, "apply_command")
			token, err := url.QueryUnescape(strings.TrimSuffix(strings.TrimPrefix(apply, prefix), "'"))
			if !strings.HasPrefix(apply, prefix) || err != nil || token == "" {
				t.Fatalf("apply command %q", apply)
			}
			kubeToken = token
			kubeEnroll(t, "gpu-1")
		},
		after: func(t *testing.T, _ rotation) {
			// The node token of another node was regenerated; this one's is
			// still the one it reports with.
			if err := reporter.Once(ctx); err != nil {
				t.Fatalf("slurm report after the rotation: %v", err)
			}
			second, err := agentslurm.Enroll(ctx, nil, w.env.URL(), entry.Token, "labcluster", "gpu1", w.t.TempDir(), false)
			if err != nil || second.NodeUUID == "" || second.NodeUUID == slurmNode.NodeUUID {
				t.Fatalf("slurm enroll after the rotation = %+v, %v", second, err)
			}
			kubeEnroll(t, "gpu-2")
		},
	}
}

// C6: a model is downloaded from the model hub onto a node, before (the
// peer) and after (the rotated node, with its new token).
func (w *world) rowHubDownload() row {
	var modelID uint
	download := func(t *testing.T, node string) {
		w.call(t, w.admin, http.MethodPost, fmt.Sprintf("/api/v1/models/%d/download", modelID), map[string]any{"node_uuid": w.node(node).UUID}, http.StatusAccepted)
		nodeID := w.nodeRow(t, node).ID
		var mf *store.ModelFile
		if !w.env.EventuallyNoFail(60*time.Second, func() bool {
			mf, _ = w.env.Store().ModelFileByModelNode(modelID, nodeID)
			return mf != nil && (mf.State == proto.MFPresent || mf.State == proto.MFFailed)
		}) || mf.State != proto.MFPresent || mf.Downloaded <= 0 || mf.Downloaded != mf.SizeBytes {
			t.Fatalf("hub download onto %s: %+v", node, mf)
		}
	}
	return row{cell: "C6",
		before: func(t *testing.T) {
			var created struct {
				ID uint `json:"id"`
			}
			decode(t, w.call(t, w.admin, http.MethodPost, "/api/v1/models", map[string]any{"source": "huggingface", "source_id": w.hub.Repo, "revision": w.hub.Revision, "name": "hub-model"}, http.StatusCreated), &created)
			modelID = created.ID
			download(t, peerNode)
		},
		after: func(t *testing.T, _ rotation) { download(t, rotatedNode) },
	}
}

// C7: a model is copied from the steady node to another over the nodes' data
// lanes, before (to the peer) and after (to the rotated node).
func (w *world) rowPeerSync() row {
	var model *store.Model
	weights := bytes.Repeat([]byte("peer-weight-"), 128)
	sync := func(t *testing.T, target string) {
		w.call(t, w.admin, http.MethodPost, fmt.Sprintf("/api/v1/models/%d/nodes/%s/sync", model.ID, w.node(target).UUID), map[string]string{"source_node": w.node(steadyNode).UUID}, http.StatusAccepted)
		nodeID := w.nodeRow(t, target).ID
		var mf *store.ModelFile
		if !w.env.EventuallyNoFail(60*time.Second, func() bool {
			mf, _ = w.env.Store().ModelFileByModelNode(model.ID, nodeID)
			return mf != nil && (mf.State == proto.MFPresent || mf.State == proto.MFFailed)
		}) || mf.State != proto.MFPresent || mf.Acquisition != proto.ModelAcquirePeer {
			t.Fatalf("peer sync onto %s: %+v", target, mf)
		}
		if got, err := os.ReadFile(filepath.Join(mf.Path, "model.safetensors")); err != nil || !bytes.Equal(got, weights) {
			t.Fatalf("peer sync onto %s copied %d bytes, %v", target, len(got), err)
		}
	}
	return row{cell: "C7",
		before: func(t *testing.T) {
			var err error
			model, err = w.env.Store().UpsertModel(&store.Model{Source: "huggingface", SourceID: "rotation/peer-model", Revision: "main", Name: "peer-model",
				Arch: "Qwen3ForCausalLM", WeightBytes: 1 << 30, Meta: `{"model_type":"qwen3","num_hidden_layers":1,"hidden_size":256,"num_attention_heads":8,"num_key_value_heads":8,"max_position_embeddings":2048}`})
			if err != nil {
				t.Fatal(err)
			}
			// The steady node's copy outlives this step: the after step
			// copies it again.
			dir := w.t.TempDir()
			config := `{"model_type":"qwen3"}`
			writeFile(t, filepath.Join(dir, "config.json"), config)
			writeFile(t, filepath.Join(dir, "model.safetensors"), string(weights))
			if _, err := w.env.Store().RegisterModelFile(store.FileRef{ModelID: model.ID, NodeID: w.nodeRow(t, steadyNode).ID}, dir, int64(len(config)+len(weights))); err != nil {
				t.Fatal(err)
			}
			sync(t, peerNode)
		},
		after: func(t *testing.T, _ rotation) { sync(t, rotatedNode) },
	}
}

// C8: an image is relayed from the steady node to another, before (to the
// peer) and after (to the rotated node).
func (w *world) rowImageSync() row {
	var img *store.Image
	sync := func(t *testing.T, target string) {
		w.call(t, w.admin, http.MethodPost, fmt.Sprintf("/api/v1/images/%d/nodes/%s/sync", img.ID, w.node(target).UUID), map[string]string{"source_node": w.node(steadyNode).UUID}, http.StatusAccepted)
		nodeID := w.nodeRow(t, target).ID
		var row *store.ImageNode
		if !w.env.EventuallyNoFail(60*time.Second, func() bool {
			row, _ = w.env.Store().ImageNode(img.ID, nodeID)
			return row != nil && (row.State == store.ImageStatePresent || row.State == store.ImageStateFailed)
		}) || row.State != store.ImageStatePresent {
			t.Fatalf("image sync onto %s: %+v", target, row)
		}
		if ok, err := w.node(target).Driver.ImageExists(context.Background(), img.ImageRef); err != nil || !ok {
			t.Fatalf("image sync onto %s: the node's runtime does not have %s", target, img.ImageRef)
		}
	}
	return row{cell: "C8",
		before: func(t *testing.T) {
			const archiveSize int64 = 1 << 20
			steady := w.node(steadyNode)
			steady.Driver.SetArchiveSize(archiveSize)
			var err error
			img, err = w.env.Store().UpsertImage(&store.Image{ImageRef: "example/relay:test", Engine: "vllm", Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			if err := steady.Driver.PullImage(context.Background(), img.ImageRef, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := w.env.Store().UpsertImageNode(&store.ImageNode{ImageID: img.ID, ImageVersionID: img.ID, NodeID: w.nodeRow(t, steadyNode).ID, State: store.ImageStatePresent, SizeBytes: archiveSize}); err != nil {
				t.Fatal(err)
			}
			sync(t, peerNode)
		},
		after: func(t *testing.T, _ rotation) { sync(t, rotatedNode) },
	}
}

// C10: files are uploaded to, listed on and downloaded from a storage
// through a node, before (the steady node) and after (the steady node again,
// and the rotated one).
func (w *world) rowStorageFiles() row {
	var storageID uint
	files := func() string { return fmt.Sprintf("/api/v1/storages/%d/files", storageID) }
	roundTrip := func(t *testing.T, node, name, content string) {
		uuid := w.node(node).UUID
		raw := w.call(t, w.admin, http.MethodPut, files()+"/upload?"+query(map[string]string{"node_uuid": uuid, "path": "files/" + name}), []byte(content), http.StatusOK)
		var up struct {
			Bytes int64 `json:"bytes"`
		}
		decode(t, raw, &up)
		if up.Bytes != int64(len(content)) {
			t.Fatalf("upload through %s wrote %d bytes: %s", node, up.Bytes, raw)
		}
		w.listsFile(t, files()+"?"+query(map[string]string{"node_uuid": uuid, "path": "files"}), name)
		got := w.call(t, w.admin, http.MethodGet, files()+"/download?"+query(map[string]string{"node_uuid": uuid, "path": "files/" + name}), nil, http.StatusOK)
		if string(got) != content {
			t.Fatalf("download through %s = %q", node, got)
		}
	}
	return row{cell: "C10",
		before: func(t *testing.T) {
			var created struct {
				ID uint `json:"id"`
			}
			decode(t, w.call(t, w.admin, http.MethodPost, "/api/v1/storages", map[string]any{"name": "shelf", "type": proto.StorageLocal,
				"path": filepath.Join(w.probeRoot, "shelf"), "enabled": true, "all_nodes": true}, http.StatusCreated), &created)
			storageID = created.ID
			for _, node := range []string{steadyNode, rotatedNode} {
				nodeID := w.nodeRow(t, node).ID
				w.env.Eventually(t, 30*time.Second, func() bool {
					state, err := w.env.Store().StorageNodeStateFor(storageID, nodeID)
					return err == nil && state.State == proto.StorageStateReady && state.Writable
				})
			}
			roundTrip(t, steadyNode, "before.txt", "written before the rotation")
		},
		after: func(t *testing.T, _ rotation) {
			uuid := w.node(steadyNode).UUID
			w.listsFile(t, files()+"?"+query(map[string]string{"node_uuid": uuid, "path": "files"}), "before.txt")
			roundTrip(t, steadyNode, "after-steady.txt", "written after the rotation")
			roundTrip(t, rotatedNode, "after-rotated.txt", "written through the rotated node")
		},
	}
}

// listsFile holds that a listing at path names name.
func (w *world) listsFile(t *testing.T, path, name string) {
	t.Helper()
	raw := w.call(t, w.admin, http.MethodGet, path, nil, http.StatusOK)
	var listing struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	decode(t, raw, &listing)
	for _, item := range listing.Items {
		if item.Name == name {
			return
		}
	}
	t.Fatalf("%s does not list %s: %s", path, name, raw)
}

// D3: a node's file system is browsed through its agent, before and after,
// on the rotated node too.
func (w *world) rowNodeFS() row {
	dir := w.t.TempDir()
	writeFile(w.t, filepath.Join(dir, "weights.bin"), "weights")
	browse := func(t *testing.T, node string) {
		w.listsFile(t, "/api/v1/nodes/"+w.node(node).UUID+"/fs?"+query(map[string]string{"path": dir}), "weights.bin")
	}
	return row{cell: "D3",
		before: func(t *testing.T) { browse(t, steadyNode); browse(t, rotatedNode) },
		after:  func(t *testing.T, _ rotation) { browse(t, steadyNode); browse(t, rotatedNode) },
	}
}

// C12: a Cloud host installed before the rotation is handed the platform key
// of then, one installed after it the new one, and both nodes serve.
func (w *world) rowCloudInstall() row {
	var providerPath, firstNode string
	var oldFingerprint string
	return row{cell: "C12",
		before: func(t *testing.T) {
			key, _, err := w.env.Store().PlatformSSHKey()
			if err != nil {
				t.Fatal(err)
			}
			oldFingerprint = key.Fingerprint
			providerPath = w.addProvider(t)
			firstNode = w.installCloudHost(t, providerPath, "host-before")
			if got := w.cloud.platformKeyFor("192.0.2.10"); got != oldFingerprint {
				t.Fatalf("the install before the rotation was handed key %s, want %s", got, oldFingerprint)
			}
		},
		after: func(t *testing.T, r rotation) {
			if r.oldFingerprint != oldFingerprint {
				t.Fatalf("the key rotated was %s, the install had %s", r.oldFingerprint, oldFingerprint)
			}
			second := w.installCloudHost(t, providerPath, "host-after")
			if got := w.cloud.platformKeyFor("192.0.2.11"); got != r.newFingerprint {
				t.Fatalf("the install after the rotation was handed key %s, want the new %s", got, r.newFingerprint)
			}
			for _, uuid := range []string{firstNode, second} {
				if !w.env.Hub().Online(uuid) {
					t.Fatalf("Cloud node %s is offline", uuid)
				}
			}
		},
	}
}
