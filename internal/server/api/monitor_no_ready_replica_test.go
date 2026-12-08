package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
)

// TestMonitorDeploymentSummaryWireCarriesNoReadyReplica pins the literal
// wire shape of the service page's summary, including no_ready_replica: the
// page shows its "no replica is ready" warning from this field alone.
func TestMonitorDeploymentSummaryWireCarriesNoReadyReplica(t *testing.T) {
	for _, tc := range []struct {
		name string
		flag bool
		want string
	}{
		{"warned", true, `{"id":42,"name":"Qwen3-32B","engine":"sglang","placement":{"nodes":["gpu-a"],"nnodes":1,"gpus_per_node":2,"tensor_parallel":2},"replicas":{"ready":0,"desired":1},"no_ready_replica":true}`},
		{"not warned", false, `{"id":42,"name":"Qwen3-32B","engine":"sglang","placement":{"nodes":["gpu-a"],"nnodes":1,"gpus_per_node":2,"tensor_parallel":2},"replicas":{"ready":0,"desired":1},"no_ready_replica":false}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, signer, token := monitorTestToken(t)
			fake := &fakeMonitorService{deployment: dto.MonitorDeployment{
				Deployment: dto.MonitorDeploymentSummary{
					ID: 42, Name: "Qwen3-32B", Engine: "sglang",
					Placement:      dto.MonitorPlacement{Nodes: []string{"gpu-a"}, NNodes: 1, GPUsPerNode: 2, TensorParallel: 2},
					Replicas:       dto.MonitorReplicaCount{Ready: 0, Desired: 1},
					NoReadyReplica: tc.flag,
				},
				Charts: dto.MonitorCharts{Latency: []dto.MonitorSeries{}, Concurrency: []dto.MonitorSeries{}, KV: []dto.MonitorSeries{}, Throughput: []dto.MonitorSeries{}, StageTime: []dto.MonitorSeries{}, Preemptions: []dto.MonitorSeries{}},
			}}
			r := Router(Deps{Store: st, AuthSigner: signer, Monitor: fake})
			req := httptest.NewRequest(http.MethodGet, "/api/v1/monitor/deployments/42", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if got := string(body["deployment"]); got != tc.want {
				t.Fatalf("deployment wire =\n%s\nwant\n%s", got, tc.want)
			}
			var round dto.MonitorDeploymentSummary
			if err := json.Unmarshal(body["deployment"], &round); err != nil {
				t.Fatal(err)
			}
			if round.NoReadyReplica != tc.flag {
				t.Fatalf("round-tripped no_ready_replica = %v, want %v", round.NoReadyReplica, tc.flag)
			}
		})
	}
}
