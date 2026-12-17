package extapi

// KindTenantCapacity is the tenant capacity table (ADR 0136 decision 11.4):
// how many tenants the installation may hold at most. Only a compiled module
// pushes it, in process: no manifest may ask for push:tenant_capacity and no
// plugin is offered table.tenant_capacity, so its body is not part of the
// frozen gwx/1 corpus yet (ModuleTableKinds). A later version only adds
// fields.
const KindTenantCapacity = "tenant_capacity"

// TenantCapacityV1 is table.tenant_capacity@1: the most tenants one owner
// allows. The server keeps the lowest MaxTenants any owner pushes, with that
// owner's Refuse, so one owner never loosens another's capacity. It limits
// only the creation of a tenant: a capacity below the tenants that exist
// changes none of them.
type TenantCapacityV1 struct {
	// MaxTenants is the most tenants there may be, the default tenant
	// counted, 1 to 2^53-1; null (or absent) sets no capacity.
	MaxTenants *int64 `json:"max_tenants"`
	// Refuse is the notice a creation past MaxTenants is refused with, a
	// code the pushing owner lists.
	Refuse Notice `json:"refuse"`
}

func (*TenantCapacityV1) TableKind() string { return KindTenantCapacity }
func (*TenantCapacityV1) TableSchema() int  { return 1 }

// Validate checks the body's rules: a refusal notice, and a capacity that
// at least holds the default tenant.
func (t *TenantCapacityV1) Validate() error {
	f := t.Refuse.validate("refuse")
	if f == nil && t.MaxTenants != nil {
		f = inRange("max_tenants", *t.MaxTenants, 1, maxSafeInteger)
	}
	if f != nil {
		return stateRejected(KindTenantCapacity, f)
	}
	return nil
}
