package conn

// HelloInventory is a handler's report of what the node holds and what its
// runtime can do, for the hello.
type HelloInventory interface {
	HelloInventory() Inventory
}

// Inventory is what a node's hello reports beside its capabilities.
type Inventory struct {
	// AssetDigests is the validated runtime asset cache.
	AssetDigests []string
	// ManagedDirGroups are the managed directory groups the node holds;
	// ManagedDirs says it can hold them, and the hello then advertises
	// proto.CapManagedDirs.
	ManagedDirGroups []string
	ManagedDirs      bool
	// ResourceLimitsKnown says the node's runtime was asked whether it can
	// enforce container limits. ResourceLimitsUnavailable is the answer: ""
	// declares proto.CapLaunchResourceLimits, a code goes in
	// Hello.ResourceLimitsUnavailable instead.
	ResourceLimitsKnown       bool
	ResourceLimitsUnavailable string
}
