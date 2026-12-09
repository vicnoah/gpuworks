package app

import (
	"errors"
	"strings"
	"testing"

	"gpuworks.ai/gpuworks/internal/proto"
	"gpuworks.ai/gpuworks/internal/server/aihelper"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// Run with the tag the server's tests take, as make test does:
//
//	CGO_ENABLED=0 go test -tags tenantguard -run TestAskAboutAnotherTenants ./internal/server/app/

// An ask about another tenant's deployment or instance is refused as one
// about a missing subject (ADR 0099 decision 6), so its name, launch
// command, events and logs are never seeded into the conversation; the
// subject's own tenant is seeded as before.
func TestAskAboutAnotherTenantsSubjectReadsAsMissing(t *testing.T) {
	f := newAIFixture(t, "app_ai_tenant_subject")
	f.configureLLM(t, &scriptedLLM{})
	in := f.instance(t, "ai-tenant-inst", proto.InstFailed, "engine exited", nil)
	if err := f.st.DB().Create(&store.Tenant{ID: 2, Slug: "second", Name: "Second"}).Error; err != nil {
		t.Fatal(err)
	}
	mine, theirs := uint(store.DefaultTenantID), uint(2)
	for _, c := range []struct {
		name, task      string
		target, missing aihelper.Target
		seeded          string
	}{
		{"instance", aihelper.TaskInstanceDiagnose, aihelper.Target{InstanceUUID: in.UUID}, aihelper.Target{InstanceUUID: "no-such-instance"}, "engine exited"},
		{"deployment", aihelper.TaskDeploymentUnscheduled, aihelper.Target{DeploymentID: f.dep.ID}, aihelper.Target{DeploymentID: 999999}, f.dep.Name},
		{"free question about an instance", aihelper.TaskAsk, aihelper.Target{InstanceUUID: in.UUID}, aihelper.Target{InstanceUUID: "no-such-instance"}, "engine exited"},
		{"free question about a deployment", aihelper.TaskAsk, aihelper.Target{DeploymentID: f.dep.ID}, aihelper.Target{DeploymentID: 999999}, f.dep.Name},
	} {
		t.Run(c.name, func(t *testing.T) {
			ask := func(tenant uint, target aihelper.Target) (preparedAsk, error) {
				return f.ai.prepare(aihelper.AskRequest{Tenant: tenant, Task: c.task, Target: target, Question: "why?"})
			}
			_, missing := ask(theirs, c.missing)
			if !errors.Is(missing, store.ErrNotFound) {
				t.Fatalf("a missing subject = %v, want ErrNotFound", missing)
			}
			if _, other := ask(theirs, c.target); !errors.Is(other, store.ErrNotFound) || other.Error() != missing.Error() {
				t.Fatalf("another tenant's subject = %v, want %v as for a missing one", other, missing)
			}
			own, err := ask(mine, c.target)
			if err != nil {
				t.Fatalf("its own tenant's subject = %v", err)
			}
			if len(own.messages) < 2 || !strings.Contains(own.messages[1].Content, c.seeded) {
				t.Fatalf("its own tenant's subject was not seeded with %q: %+v", c.seeded, own.messages)
			}
		})
	}
}
