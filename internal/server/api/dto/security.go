package dto

// SecuritySettings are the platform-wide security switches (store.SecurityPolicy).
type SecuritySettings struct {
	// PlaygroundPreviewNetwork lets the playground HTML preview make network
	// requests; off by default.
	PlaygroundPreviewNetwork bool `json:"playground_preview_network"`
	// InferenceOpenAccess lets /v1 accept a request that presents no API key.
	// Off by default: the gateway requires a key unless an administrator
	// explicitly opens it.
	InferenceOpenAccess bool `json:"inference_open_access"`
	// ContainerHostAccess lets a deployment's own container options take host
	// access (ADR 0129). Off by default: such docker args and mounts are
	// refused unless an administrator allows them.
	ContainerHostAccess bool `json:"container_host_access"`
}
