package cloud

import (
	"context"
	"fmt"

	"gpuworks.ai/gpuworks/internal/server/messages"
	"gpuworks.ai/gpuworks/internal/server/provider"
)

// The reasons of PROVIDER_IN_USE (messages.ErrorProviderInUse).
const (
	providerInUseLinkedNodes      = "linked_nodes"
	providerInUseUnreleasedLeases = "unreleased_leases"
)

// PreDeleteCheck refuses deleting the account while Cloud compute nodes are
// linked to it or its resource leases are not confirmed released
// (PROVIDER_IN_USE with the reason).
func (d *Driver) PreDeleteCheck(ctx context.Context, providerID uint) error {
	if d.store == nil {
		return fmt.Errorf("Cloud resource store is not configured")
	}
	ledger := d.store.CloudLedger()
	linked, err := ledger.HasProviderNodes(ctx, providerID)
	if err != nil {
		return err
	}
	if linked {
		return messages.WrapProductError(messages.ErrorProviderInUse, provider.ErrProviderInUse.Error()+": remove the linked Cloud compute nodes first",
			map[string]any{"reason": providerInUseLinkedNodes}, provider.ErrProviderInUse)
	}
	inUse, err := ledger.HasUnreleasedProviderLeases(ctx, providerID)
	if err != nil {
		return err
	}
	if inUse {
		return messages.WrapProductError(messages.ErrorProviderInUse, provider.ErrProviderInUse.Error()+": confirm all Cloud resource leases are released first",
			map[string]any{"reason": providerInUseUnreleasedLeases}, provider.ErrProviderInUse)
	}
	return nil
}

var _ provider.PreDeleteChecker = (*Driver)(nil)
