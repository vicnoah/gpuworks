//go:build !unix

package hostidentity

// ownedBy has no owner to report on other systems.
func ownedBy(uint32) any { return nil }
