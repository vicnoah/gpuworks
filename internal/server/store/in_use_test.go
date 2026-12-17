package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/messages"
)

// referrerIDs are the ids of the users of kind a refusal names, every
// tenant's, in its order.
func referrerIDs(e *InUseError, kind string) []uint {
	g, _ := e.Group(kind)
	out := make([]uint, 0, len(g.Items))
	for _, item := range g.Items {
		out = append(out, item.ID)
	}
	return out
}

// referrerUUIDs are the UUIDs of the users of kind a refusal names.
func referrerUUIDs(e *InUseError, kind string) []string {
	g, _ := e.Group(kind)
	out := make([]string, 0, len(g.Items))
	for _, item := range g.Items {
		out = append(out, item.UUID)
	}
	return out
}

// inUseOf is err as a refusal of code, or fails the test.
func inUseOf(t *testing.T, err error, code string) *InUseError {
	t.Helper()
	var refused *InUseError
	if !errors.As(err, &refused) || refused.Code != code {
		t.Fatalf("err = %v, want a %s refusal", err, code)
	}
	return refused
}

// The params of a refusal (ADR 0138 decision 4): the caller sees its own
// tenant's users and platform users, at most VisibleReferrers of them, and
// the count of all of them; the codes that offer deleting the users
// together carry the flag, and the three codes that carried count keep it.
//
//	go test -tags tenantguard -count=1 -run '^TestInUseParams' ./internal/server/store/
func TestInUseParamsListOnlyWhatTheCallerSees(t *testing.T) {
	refs := []DeploymentReference{
		{ID: 1, Name: "mine", State: DeployStopped, TenantID: 1},
		{ID: 2, Name: "theirs", State: DeployActive, TenantID: 2, Instances: 3},
	}
	got, err := json.Marshal(NodeInUse(refs, Deleter{Tenant: 1}).Params(1))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"count":1,"deletable_with_deployments":false,"deployment_count":2,"deployments":[{"id":1,"instances":0,"name":"mine","state":"stopped"}],"other_tenants":1}`
	if string(got) != want {
		t.Fatalf("params = %s\nwant     %s", got, want)
	}
	if got, _ := json.Marshal(NodeInUse(refs, Deleter{Tenant: 2}).Params(2)); string(got) != `{"count":1,"deletable_with_deployments":false,"deployment_count":2,"deployments":[{"id":2,"instances":3,"name":"theirs","state":"active"}],"other_tenants":1}` {
		t.Fatalf("the other tenant's params = %s", got)
	}
}

func TestInUseParamsCapTheListAndKeepTheCount(t *testing.T) {
	var refs []DeploymentReference
	for i := range VisibleReferrers + 5 {
		refs = append(refs, DeploymentReference{ID: uint(i + 1), Name: fmt.Sprint("d", i), State: DeployStopped, TenantID: DefaultTenantID})
	}
	params := modelInUse(refs, Deleter{Tenant: DefaultTenantID}).Params(DefaultTenantID)
	if list := params["deployments"].([]map[string]any); len(list) != VisibleReferrers {
		t.Fatalf("%d listed, want %d", len(list), VisibleReferrers)
	}
	if params["deployment_count"] != VisibleReferrers+5 || params["count"] != VisibleReferrers+5 || params["deletable_with_deployments"] != true {
		t.Fatalf("params = %v", params)
	}
}

func TestInUseParamsOfCountedKinds(t *testing.T) {
	for _, c := range []struct {
		name string
		err  *InUseError
		want string
	}{
		{"instances on a node", NodeHasInstances(3), `{"instance_count":3}`},
		{"an image", imageInUse(map[string]imageReferences{"a": {Deployments: 1, Models: 2}, "b": {Instances: 4}}),
			`{"deployment_count":1,"instance_count":4,"model_count":2}`},
		{"a priority class", &InUseError{Code: messages.ErrorPriorityClassInUse, IsDefault: true, Referrers: []ReferrerGroup{{Kind: "api_key", Count: 2}}},
			`{"api_key_count":2,"is_default":true}`},
		{"a slurm entry's nodes", SlurmClusterNodesInUse([]DeploymentReference{{ID: 4, Name: "x", State: DeployStopped}}),
			`{"count":1,"deployment_count":1,"deployments":[{"id":4,"instances":0,"name":"x","state":"stopped"}]}`},
	} {
		got, err := json.Marshal(c.err.Params(DefaultTenantID))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != c.want {
			t.Errorf("%s: params = %s, want %s", c.name, got, c.want)
		}
	}
	if imageInUse(map[string]imageReferences{"a": {}}) != nil {
		t.Fatal("an image nothing references was refused")
	}
}

func TestInUseErrorIsItsSentinel(t *testing.T) {
	if err := error(NodeInUse(nil, Deleter{})); !errors.Is(err, ErrReferenced) {
		t.Fatalf("%v is not ErrReferenced", err)
	}
	var product *messages.ProductError
	if errors.As(error(NodeInUse(nil, Deleter{})), &product) {
		t.Fatal("a refusal is rendered for its caller by the API, not read as a product error with no caller")
	}
}

// deletableWith is the refusal's deletable_with_deployments.
func deletableWith(e *InUseError) bool {
	g, _ := e.Group("deployment")
	return g.DeletableWith
}

// refusedInstances is the instances the refusal counts for deployment id.
func refusedInstances(e *InUseError, id uint) int {
	g, _ := e.Group("deployment")
	for _, item := range g.Items {
		if item.ID == id {
			return item.Instances
		}
	}
	return -1
}
