package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/scheduler"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// limitsHub is a hub whose agents advertise caps and say why they cannot
// enforce container limits, as hub.Hub reports both from the hello.
type limitsHub struct {
	*capsHub
	unavailable map[string]string
}

func (h *limitsHub) ResourceLimitsUnavailable(uuid string) string { return h.unavailable[uuid] }

// The controller launches with the limits the site default resolves to, on
// an agent that can enforce them (ADR 0121). An agent that cannot is not sent
// the launch: the deployment waits with a refusal that carries the agent's
// reason code and runtime.
func TestControllerLaunchesWithTheSiteLimitsOnlyWhereTheyAreEnforced(t *testing.T) {
	for i, tc := range []struct {
		name        string
		caps        []string
		unavailable string
	}{
		{"enforcing agent", []string{proto.CapLaunchResourceLimits}, ""},
		{"runveil agent", []string{proto.CapManagedDirs}, proto.ErrorResourceLimitsRuntimeUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, node, dep := limitsDeployment(t, fmt.Sprintf("%d", i), tc.unavailable != "")
			hub := &limitsHub{capsHub: &capsHub{
				distributedTestHub: &distributedTestHub{online: map[string]bool{node.UUID: true}, updates: map[string][]proto.StateUpdate{}},
				caps:               map[string][]string{node.UUID: tc.caps},
			}, unavailable: map[string]string{node.UUID: tc.unavailable}}
			c := New(st, hub, nil)
			if err := c.reconcileDeployment(context.Background(), dep.ID); err != nil {
				t.Fatalf("reconcile: %v", err)
			}
			updates := hub.updates[node.UUID]
			if tc.unavailable == "" {
				if len(updates) != 1 || len(updates[0].Instances) != 1 {
					t.Fatalf("state updates=%+v, want one instance push", updates)
				}
				want := proto.ContainerResources{CPUMillis: 4000, MemoryBytes: 32 << 30, CPUSource: proto.ContainerResourceSourceSiteDefault, MemorySource: proto.ContainerResourceSourceSiteDefault}
				if got := updates[0].Instances[0].Resources; got == nil || *got != want {
					t.Fatalf("launch resources = %+v, want %+v", got, want)
				}
				return
			}
			for _, update := range updates {
				if len(update.Instances) > 0 {
					t.Fatalf("an agent that cannot enforce limits was sent %+v", update.Instances)
				}
			}
			latest, found, err := st.LatestScheduleEvent(dep.ID)
			if err != nil || !found || !strings.Contains(latest.Data, `"code":"`+scheduler.ReasonAgentCapabilityMissing+`"`) ||
				!strings.Contains(latest.Data, `"unavailable_code":"`+tc.unavailable+`"`) || !strings.Contains(latest.Data, `"runtime":"udocker"`) {
				t.Fatalf("latest schedule event = %+v %v %v", latest, found, err)
			}
		})
	}
}

// limitsDeployment opens a store whose site default limits every card to 4
// CPUs and 32 GiB and holds one single-card deployment on one node, which runs
// udocker when udocker is set.
func limitsDeployment(t *testing.T, suffix string, udocker bool) (*store.Store, *store.Node, *store.Deployment) {
	t.Helper()
	st, err := store.Open(memdb.DSN(t, "controller_resource_limits_"+suffix), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.SetContainerResourcePolicy(store.ContainerResourcePolicy{CPUPerCardMillis: 4000, MemoryPerCardBytes: 32 << 30}); err != nil {
		t.Fatal(err)
	}
	node := sparseGPUNode(t, st, "limits-node-"+suffix)
	if udocker {
		if err := st.DB().Model(&store.Node{}).Where("id = ?", node.ID).Update("runtime_driver", "udocker").Error; err != nil {
			t.Fatal(err)
		}
	}
	model, err := st.UpsertModel(&store.Model{
		Source: "huggingface", SourceID: "fixture/limits-" + suffix, Revision: "main", Name: "limits",
		WeightBytes: 1 << 30,
		Meta:        `{"model_type":"qwen3","num_hidden_layers":1,"hidden_size":256,"num_attention_heads":8,"num_key_value_heads":8,"max_position_embeddings":2048}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertModelFile(&store.ModelFile{ModelID: model.ID, NodeID: node.ID, State: proto.MFPresent, Path: "/models/limits"}); err != nil {
		t.Fatal(err)
	}
	dep, err := createTestDeployment(t, st, &store.Deployment{
		Name: "limits", ModelID: model.ID, NodeID: node.ID, Engine: "vllm", State: "active",
		Placement: `{"tp":1,"gpus":[6]}`, QuickParams: `{"max_model_len":512}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	return st, node, dep
}

// An instance launched before the upgrade got its memory limit from
// --memory in its docker args; the upgrade moves that limit into the
// deployment's field and leaves the instance's recorded launch alone. The
// next reconcile replaces nothing and pushes that same launch, so the
// container keeps the one limit it has, not a second one from the field (ADR
// 0121 decision 8).
func TestUpgradeReplacesNoInstanceLaunchedWithADockerArgLimit(t *testing.T) {
	st, node, dep := limitsDeployment(t, "upgrade", false)
	hub := &limitsHub{capsHub: &capsHub{
		distributedTestHub: &distributedTestHub{online: map[string]bool{node.UUID: true}, updates: map[string][]proto.StateUpdate{}},
		caps:               map[string][]string{node.UUID: {proto.CapLaunchResourceLimits}},
	}}
	c := New(st, hub, nil)
	if err := c.reconcileDeployment(context.Background(), dep.ID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	instances, err := st.InstancesForDeployment(dep.ID)
	if err != nil || len(instances) != 1 {
		t.Fatalf("instances = %+v err=%v", instances, err)
	}
	// What the instance was launched with before the upgrade: the limit in
	// its docker args, no typed limits. What the upgrade leaves in the
	// deployment row: the same limit in the field.
	launched, err := instances[0].DesiredState()
	if err != nil {
		t.Fatal(err)
	}
	launched.Resources = nil
	launched.DockerArgs = append(launched.DockerArgs, "--memory=64g")
	raw, err := json.Marshal(launched)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Model(&store.Instance{}).Where("id = ?", instances[0].ID).Updates(map[string]any{"spec": string(raw), "state": proto.InstRunning}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Model(&store.Deployment{}).Where("id = ?", dep.ID).Update("memory_limit_bytes", int64(64<<30)).Error; err != nil {
		t.Fatal(err)
	}
	hub.updates[node.UUID] = nil
	if err := c.reconcileDeployment(context.Background(), dep.ID); err != nil {
		t.Fatalf("reconcile after the upgrade: %v", err)
	}
	after, err := st.InstancesForDeployment(dep.ID)
	if err != nil || len(after) != 1 || after[0].UUID != instances[0].UUID || after[0].State != proto.InstRunning {
		t.Fatalf("instances after the upgrade = %+v err=%v, want the same running instance", after, err)
	}
	for _, update := range hub.updates[node.UUID] {
		for _, pushed := range update.Instances {
			if pushed.UUID != instances[0].UUID || pushed.Resources != nil || !slices.Equal(pushed.DockerArgs, launched.DockerArgs) {
				t.Fatalf("pushed %+v, want the launch the instance has", pushed)
			}
		}
	}
}
