package app

import (
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api"
	"gpuworks.ai/gpuworks/internal/server/automation"
	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/featuregate"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

type fixedPlatformLimit api.PlatformLimit

func (l fixedPlatformLimit) PlatformLimit() api.PlatformLimit { return api.PlatformLimit(l) }

// The automation skips a schedule's order by the limit it reads here: a
// raising replica order under any limit, a wake only while the server is
// locked. ReadOnly and growth-refused therefore have to arrive as limited
// but not locked, Locked and Hidden as locked, and each with the code the
// server answers requests with.
func TestAutomationReadsThePlatformLimit(t *testing.T) {
	growth := messages.NewProductError("ACME_OVER_QUOTA", "over quota", nil)
	notice := messages.NewProductError("ACME_EXPIRED", "expired", nil)
	cases := []struct {
		name  string
		limit api.PlatformLimit
		want  automation.Limit
	}{
		{"full", api.PlatformLimit{Access: featuregate.Full}, automation.Limit{}},
		{"full with growth refused", api.PlatformLimit{Access: featuregate.Full, Growth: growth},
			automation.Limit{Limited: true, Code: "ACME_OVER_QUOTA"}},
		{"read-only", api.PlatformLimit{Access: featuregate.ReadOnly},
			automation.Limit{Limited: true, Code: messages.ErrorPlatformReadOnly}},
		{"read-only with its notice and growth", api.PlatformLimit{Access: featuregate.ReadOnly, Notice: notice, Growth: growth},
			automation.Limit{Limited: true, Code: "ACME_EXPIRED"}},
		{"locked", api.PlatformLimit{Access: featuregate.Locked},
			automation.Limit{Limited: true, Locked: true, Code: messages.ErrorPlatformLocked}},
		{"hidden reads as locked", api.PlatformLimit{Access: featuregate.Hidden},
			automation.Limit{Limited: true, Locked: true, Code: messages.ErrorPlatformLocked}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := automationLimits{platform: fixedPlatformLimit(tc.limit)}.PlatformLimit()
			if got != tc.want {
				t.Fatalf("PlatformLimit() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestScheduledReplicasGrowReadsTheStoredCount(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, "automation_limits_"+strings.ReplaceAll(t.Name(), "/", "_")), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	model, err := st.UpsertModel(&store.Model{Source: "huggingface", SourceID: "org/limits", Name: "limits", WeightBytes: 2 << 30, Dtype: "bfloat16"})
	if err != nil {
		t.Fatal(err)
	}
	dep, err := createDeployment(st, &store.Deployment{Name: "limits", ModelID: model.ID, ServedName: "limits", Engine: "vllm", State: store.DeployActive, Replicas: 2})
	if err != nil {
		t.Fatal(err)
	}
	limits := automationLimits{store: st}
	for _, tc := range []struct {
		replicas int
		want     bool
	}{{1, false}, {2, false}, {3, true}} {
		got, err := limits.ScheduledReplicasGrow(dep.ID, "", tc.replicas)
		if err != nil || got != tc.want {
			t.Fatalf("ScheduledReplicasGrow(%d) = %v, %v; want %v, nil", tc.replicas, got, err, tc.want)
		}
	}

	// A deployment the store cannot read is the store's error, not "does
	// not grow": the evaluator carries such an order out, and it fails as
	// it would without a limit.
	if got, err := limits.ScheduledReplicasGrow(dep.ID+100, "", 3); err == nil || got {
		t.Fatalf("ScheduledReplicasGrow(missing) = %v, %v; want false and the store's error", got, err)
	}
	_ = st.Close()
	if _, err := limits.ScheduledReplicasGrow(dep.ID, "", 3); err == nil {
		t.Fatal("ScheduledReplicasGrow after the store closed returned no error")
	}
}
