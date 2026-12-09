package deployment

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/countlimit"
	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/placement"
	"gpuworks.ai/gpuworks/internal/server/planning"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// countedService is createFixture's service judged by a real counter over
// its store, under limits the test sets; read reads the usage again.
func countedService(t *testing.T, limits ...countlimit.Limit) (s *Service, st *store.Store, modelID uint, set func(...countlimit.Limit), read func()) {
	t.Helper()
	base, st, modelID := createFixture(t)
	var in atomic.Pointer[countlimit.Limits]
	set = func(rows ...countlimit.Limit) { in.Store(countlimit.NewLimits(rows)) }
	set(limits...)
	counter := countlimit.New(countlimit.Config{Limits: in.Load, Read: func(context.Context) (map[uint]countlimit.Usage, error) { return planning.CountLimitUsage(st) }})
	read = func() {
		if err := counter.Rebuild(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	read()
	d := base.d
	d.CountLimits = counter
	return New(d), st, modelID, set, read
}

func createReq(name string, modelID uint) dto.DeployRequest {
	return dto.DeployRequest{Name: name, ServedName: name, ModelID: modelID, Engine: "vllm", Image: "example/vllm:test", NodeUUID: "uc-node"}
}

// limitRefusal is err's LIMIT_EXCEEDED parameters, failing the test when
// err is not that conflict.
func limitRefusal(t *testing.T, err error) map[string]any {
	t.Helper()
	var pe *messages.ProductError
	if KindOf(err) != KindConflict || !errors.As(err, &pe) || pe.Code() != messages.ErrorLimitExceeded {
		t.Fatalf("refusal = %v (kind %d), want a LIMIT_EXCEEDED conflict", err, KindOf(err))
	}
	return pe.Params()
}

var shareNotice = &countlimit.Notice{Code: "ACME_SHARE", Params: map[string]any{"plan": "basic"}}

// A create past the tenant's deployments is refused with the figures and
// the owner's notice, both by the snapshot and, when two creates pass it
// together, by the count in the inserting transaction; nothing is written.
//
//	go test -tags tenantguard -run 'TestCountLimit' ./internal/server/deployment/
func TestCountLimitsRefuseADeploymentPastTheLimit(t *testing.T) {
	s, st, modelID, _, read := countedService(t, countlimit.Limit{Tenant: 1, Dimension: countlimit.Deployments, Max: 1, Notice: shareNotice})
	if _, err := s.Create(context.Background(), testCaller, createReq("first", modelID)); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"dimension": "deployments", "level": "tenant", "limit": int64(1), "used": int64(1), "asked": int64(1),
		"notice": map[string]any{"code": "ACME_SHARE", "params": map[string]any{"plan": "basic"}}}
	// The snapshot has not read the first yet: the store's count refuses.
	_, err := s.Create(context.Background(), testCaller, createReq("second", modelID))
	if got := limitRefusal(t, err); !reflect.DeepEqual(got, want) {
		t.Fatalf("refused by the insert = %#v, want %#v", got, want)
	}
	read()
	_, err = s.Create(context.Background(), testCaller, createReq("second", modelID))
	if got := limitRefusal(t, err); !reflect.DeepEqual(got, want) {
		t.Fatalf("refused by the snapshot = %#v, want %#v", got, want)
	}
	if rows, _ := st.ListDeployments(); len(rows) != 1 {
		t.Fatalf("a refused create wrote a row: %d deployments", len(rows))
	}
	// Another tenant's deployments are not this tenant's.
	other := Caller{Tenant: 2, Account: 9}
	if err := st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(context.Background(), other, createReq("theirs", modelID)); err != nil && containsProductCode(err, messages.ErrorLimitExceeded) {
		t.Fatalf("tenant 2 refused under tenant 1's limit: %v", err)
	}
}

// The cards and memory a create asks are its replicas' least: cards the
// pool picks count only how many, so a limit on one model's cards or on
// memory does not refuse them; cards the operator pinned on the node count
// as its model and a whole card's memory, so a cards limit of that model
// refuses a replica past it and a memory limit in whole MiB refuses a card
// past it; a tenant under its limits creates.
func TestCountLimitsJudgeTheCardsACreateAsks(t *testing.T) {
	s, _, modelID, set, _ := countedService(t, countlimit.Limit{Tenant: 1, Dimension: countlimit.Cards, GPUModel: "H100", Max: 1},
		countlimit.Limit{Tenant: 1, Dimension: countlimit.GPUMemoryMiB, Max: 1})
	free := createReq("free", modelID)
	free.Replicas = 2
	if _, err := s.Create(context.Background(), testCaller, free); err != nil {
		t.Fatalf("cards the pool picks under a model and a memory limit: %v", err)
	}
	set(countlimit.Limit{Tenant: 1, Dimension: countlimit.Cards, GPUModel: "H100", Max: 0})
	req := createReq("pinned", modelID)
	req.Placement = &placement.Document{GPUs: []int{0}}
	_, err := s.Create(context.Background(), testCaller, req)
	if got := limitRefusal(t, err); !reflect.DeepEqual(got, map[string]any{"dimension": "cards", "gpu_model": "H100", "level": "tenant", "limit": int64(0), "used": int64(0), "asked": int64(1)}) {
		t.Fatalf("a pinned H100 replica under 0 H100 = %#v", got)
	}
	set(countlimit.Limit{Tenant: 1, Dimension: countlimit.GPUMemoryMiB, Max: 80*1024 - 1})
	one := createReq("one", modelID)
	one.Placement = &placement.Document{GPUs: []int{0}}
	_, err = s.Create(context.Background(), testCaller, one)
	if got := limitRefusal(t, err); got["dimension"] != "gpu_memory_mib" || got["asked"] != int64(80*1024) {
		t.Fatalf("a pinned 80 GiB card under 80 GiB less 1 MiB = %#v", got)
	}
	set(countlimit.Limit{Tenant: 1, Dimension: countlimit.Cards, Max: 3}, countlimit.Limit{Tenant: 1, Dimension: countlimit.GPUMemoryMiB, Max: 80 * 1024})
	fits := createReq("fits", modelID)
	fits.Placement = &placement.Document{GPUs: []int{0}}
	if _, err := s.Create(context.Background(), testCaller, fits); err != nil {
		t.Fatalf("a create under its limits: %v", err)
	}
}

// A clone is judged as a create of the caller's tenant.
func TestCountLimitsRefuseACloneAsACreate(t *testing.T) {
	s, _, modelID, _, read := countedService(t, countlimit.Limit{Tenant: 1, Dimension: countlimit.Deployments, Max: 1})
	created, err := s.Create(context.Background(), testCaller, createReq("first", modelID))
	if err != nil {
		t.Fatal(err)
	}
	read()
	cloning, err := s.Clone(testCaller, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = cloning.Create("copy")
	if got := limitRefusal(t, err); got["dimension"] != "deployments" || got["used"] != int64(1) {
		t.Fatalf("clone = %#v", got)
	}
}

// Raising the replicas or starting a stopped deployment asks the replicas
// added; a write that asks for less is never refused, even over a lowered
// limit, and what runs is not counted twice.
func TestCountLimitsJudgeScaleAndStart(t *testing.T) {
	s, st, modelID, set, read := countedService(t)
	created, err := s.Create(context.Background(), testCaller, createReq("chat", modelID))
	if err != nil {
		t.Fatal(err)
	}
	dep, err := st.GetDeployment(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInstance(&store.Instance{UUID: "chat-1", DeploymentID: dep.ID, NodeID: dep.NodeID, State: proto.InstRunning, GPUIndexes: "[0]", NNodes: 1}); err != nil {
		t.Fatal(err)
	}
	set(countlimit.Limit{Tenant: 1, Dimension: countlimit.Cards, Max: 2})
	read()
	if err := s.CheckReplicaCounts(dep, 1, 2); err != nil {
		t.Fatalf("one more card under 2: %v", err)
	}
	if got := limitRefusal(t, s.CheckReplicaCounts(dep, 1, 3)); got["used"] != int64(1) || got["asked"] != int64(2) {
		t.Fatalf("two more = %#v", got)
	}
	set(countlimit.Limit{Tenant: 1, Dimension: countlimit.Cards, Max: 0})
	for _, c := range [][2]int{{3, 1}, {1, 1}, {1, 0}} {
		if err := s.CheckReplicaCounts(dep, c[0], c[1]); err != nil {
			t.Fatalf("%d to %d replicas over a lowered limit: %v", c[0], c[1], err)
		}
	}
	if err := s.CheckStartCounts(dep); err != nil {
		t.Fatalf("starting an active deployment asks nothing: %v", err)
	}
	dep.State, dep.Replicas = store.DeployStopped, 2
	if err := s.CheckReplicaCounts(dep, 2, 5); err != nil {
		t.Fatalf("raising a stopped deployment's replicas launches nothing: %v", err)
	}
	if got := limitRefusal(t, s.CheckStartCounts(dep)); got["asked"] != int64(2) {
		t.Fatalf("start = %#v", got)
	}
}

// Without a limit the checks read nothing: a node that cannot be read does
// not fail a write of a tenant no limit binds.
func TestCountLimitsWithoutALimitReadNothing(t *testing.T) {
	s, _, _, _, _ := countedService(t, countlimit.Limit{Tenant: 2, Dimension: countlimit.Cards, Max: 0})
	dep := &store.Deployment{ID: 7, TenantID: 1, NodeID: 9999, Placement: `{"tp":8}`, Replicas: 1, State: store.DeployStopped}
	if err := s.CheckReplicaCounts(dep, 0, 100); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckStartCounts(dep); err != nil {
		t.Fatal(err)
	}
	if err := New(Deps{}).CheckReplicaCounts(dep, 0, 100); err != nil {
		t.Fatalf("no counter at all: %v", err)
	}
}
