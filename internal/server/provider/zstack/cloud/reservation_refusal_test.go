package cloud

import (
	"errors"
	"net/http"
	"testing"

	"gpuworks.ai/gpuworks/internal/server/provider"
	cloudstore "gpuworks.ai/gpuworks/internal/server/store/zstack/cloud"
)

// The controller records external_resource_unavailable and backs off only
// when the platform refused the cards: Cloud rejected the write, or the card
// is allocated, held for another host or by an unsettled operation. A failure
// on this side - the lease ledger cannot be written - is returned as it is,
// so the reconcile pass fails rather than blaming the platform (GWKS-587).
func TestCloudReservationSaysWhenThePlatformRefused(t *testing.T) {
	req := provider.InferenceNodeCreateRequest{NodeUUID: "cloud-node", InstanceUUID: "inference", GPUIndexes: []int{0}}
	isRefusal := func(err error) bool {
		var refused *provider.ReservationRefusedError
		return errors.As(err, &refused)
	}
	t.Run("Cloud rejects the write", func(t *testing.T) {
		_, svc, fixture := newCloudRuntimeFixture(t)
		fixture.reserveFailureStatus.Store(http.StatusBadRequest)
		if err := svc.BeforeCreate(t.Context(), req); err == nil || !isRefusal(err) {
			t.Fatalf("err = %v, want a refusal", err)
		}
	})
	t.Run("the card is allocated", func(t *testing.T) {
		_, svc, fixture := newCloudRuntimeFixture(t)
		fixture.allocated.Store(true)
		if err := svc.BeforeCreate(t.Context(), req); err == nil || !isRefusal(err) {
			t.Fatalf("err = %v, want a refusal", err)
		}
	})
	t.Run("an unsettled operation holds the card", func(t *testing.T) {
		_, svc, fixture := newCloudRuntimeFixture(t)
		fixture.reserveFailureStatus.Store(http.StatusGatewayTimeout)
		if err := svc.BeforeCreate(t.Context(), req); err == nil {
			t.Fatal("gateway timeout was ignored")
		}
		fixture.reserveFailureStatus.Store(0)
		other := req
		other.InstanceUUID = "another-instance"
		if err := svc.BeforeCreate(t.Context(), other); err == nil || !isRefusal(err) {
			t.Fatalf("err = %v, want a refusal", err)
		}
	})
	t.Run("the card is held for another host", func(t *testing.T) {
		st, svc, fixture := newCloudRuntimeFixture(t)
		ledger := cloudstore.New(st.DB())
		host, err := ledger.CloudHostByNodeUUID(req.NodeUUID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ledger.CreateCloudResourceLease(&cloudstore.CloudResourceLease{OperationID: "elsewhere/0", ProviderID: host.ProviderID, CloudHostID: host.ID,
			NodeUUID: "another-node", InstanceUUID: "elsewhere", ResourceType: "gpu", ResourceID: "gpu-1", Amount: 1, Unit: "device", State: cloudstore.CloudLeaseReserved}); err != nil {
			t.Fatal(err)
		}
		if err := svc.BeforeCreate(t.Context(), req); err == nil || !isRefusal(err) {
			t.Fatalf("err = %v, want a refusal", err)
		}
		if fixture.writes.Load() != 0 {
			t.Fatal("Cloud was written for a card another host holds")
		}
	})
	t.Run("the lease ledger cannot be written", func(t *testing.T) {
		st, svc, fixture := newCloudRuntimeFixture(t)
		if err := st.DB().Exec(`CREATE TRIGGER reject_lease_insert BEFORE INSERT ON cloud_resource_leases
			BEGIN SELECT RAISE(ABORT, 'injected lease write failure'); END`).Error; err != nil {
			t.Fatal(err)
		}
		err := svc.BeforeCreate(t.Context(), req)
		if err == nil || isRefusal(err) {
			t.Fatalf("err = %v, want a local failure, not a refusal", err)
		}
		if fixture.writes.Load() != 0 {
			t.Fatal("Cloud was written although the ledger was not")
		}
	})
	t.Run("a rejected write whose pending record cannot be removed", func(t *testing.T) {
		st, svc, fixture := newCloudRuntimeFixture(t)
		if err := st.DB().Exec(`CREATE TRIGGER reject_lease_delete BEFORE DELETE ON cloud_resource_leases
			BEGIN SELECT RAISE(ABORT, 'injected lease deletion failure'); END`).Error; err != nil {
			t.Fatal(err)
		}
		fixture.reserveFailureStatus.Store(http.StatusBadRequest)
		if err := svc.BeforeCreate(t.Context(), req); err == nil || isRefusal(err) {
			t.Fatalf("err = %v, want the local failure to fail the pass", err)
		}
		if _, err := cloudstore.New(st.DB()).CloudResourceLeaseByOperation("inference/0"); err != nil {
			t.Fatalf("the pending record is gone: %v", err)
		}
	})
}
