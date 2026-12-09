package api

import (
	"net/http"

	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/deployment"
	"gpuworks.ai/gpuworks/internal/server/store"
)

// requestTenant is the tenant a request acts in, and the one place the API
// derives it (ADR 0099 decision 6): the tenant of the caller's account,
// which the server reads with the account on every request
// (auth.Claims.TenantID). Until sessions and tokens carry a tenant (ADR 0094
// step 3) every credential's account is read in the default tenant, so it
// is the default tenant for every caller, and for a request that names no
// caller.
func requestTenant(r *http.Request) store.TenantID {
	if id, ok := r.Context().Value(identityKey{}).(identity); ok {
		return claimsTenant(id.claims)
	}
	return store.DefaultTenantID
}

// claimsTenant is the tenant of the account claims names, read with the
// account; the default tenant for claims that name none.
func claimsTenant(claims auth.Claims) store.TenantID {
	if claims.TenantID != 0 {
		return store.TenantID(claims.TenantID)
	}
	return store.DefaultTenantID
}

// requestDeleter is who a request that deletes platform data acts as: the
// request's tenant, and whether its caller is a platform administrator,
// which alone may delete another tenant's idle deployments together with a
// model or a node (ADR 0099 decision 7). A request that names no caller is
// none.
func requestDeleter(r *http.Request) store.Deleter {
	id, ok := r.Context().Value(identityKey{}).(identity)
	return store.Deleter{Tenant: requestTenant(r), PlatformAdministrator: ok && id.claims.PlatformAdministrator()}
}

// inTenant is the store's handle on the request's tenant.
func (a *apiHandlers) inTenant(r *http.Request) *store.TenantStore {
	return a.d.Store.InTenant(requestTenant(r))
}

// deploymentCaller is who a request that writes a deployment acts for: the
// request's tenant and the caller's account, the deployment's owner (ADR
// 0099 decision 3).
//
// Both come from the one identity the request is authenticated as, so the
// owner is always an account of the tenant the deployment is written in.
func (a *apiHandlers) deploymentCaller(r *http.Request) deployment.Caller {
	claims, ok := a.claimsFromRequest(r)
	if !ok {
		return deployment.Caller{Tenant: requestTenant(r)}
	}
	return deployment.Caller{Tenant: claimsTenant(claims), Account: claims.UserID}
}
