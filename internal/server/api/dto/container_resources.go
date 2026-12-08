package dto

// ContainerResourcesRequest is a deployment's own container limits: CPU in
// millicores (a CFS quota, not pinning), memory in bytes. For each, 0 inherits
// the template's and then the site default, -1 is an explicit no limit, and a
// positive value is the limit; anything below -1 is refused with
// CONTAINER_LIMIT_INVALID.
type ContainerResourcesRequest struct {
	CPUMillis   int64 `json:"cpu_millis"`
	MemoryBytes int64 `json:"memory_bytes"`
}

// ContainerResources is a resolved launch's container limits (ADR 0121): CPU
// in millicores and memory in bytes, zero being no limit, and the layer each
// came from (deployment, template, site_default, or none).
type ContainerResources struct {
	CPUMillis    int64  `json:"cpu_millis"`
	MemoryBytes  int64  `json:"memory_bytes"`
	CPUSource    string `json:"cpu_source"`
	MemorySource string `json:"memory_source"`
}
