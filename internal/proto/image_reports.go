package proto

// ImagePresence is the directory-driven image catalog report from an agent.
// SizeBytes is retained for legacy reports and transfer bookkeeping; it does
// not establish a runtime measurement. Zero means the legacy value is unknown.
type ImagePresence struct {
	// RuntimeSizeBytes is a separate runtime observation, never archive/progress bytes.
	// Nil means unknown; zero is a measured empty image.
	RuntimeSizeBytes *int64 `json:"runtime_size_bytes,omitempty"`
	ImageRef         string `json:"image_ref"`
	Present          bool   `json:"present"`
	SizeBytes        int64  `json:"size_bytes,omitempty"`
	// ImageID is the runtime's immutable identity. Empty means this report
	// did not observe one, so a digest already stored is left as it is.
	ImageID string `json:"image_id,omitempty"`
}

// ImageNodeStatus is an explicit image distribution progress update.
type ImageNodeStatus struct {
	ImageRef         string `json:"image_ref"`
	State            string `json:"state"`
	SizeBytes        int64  `json:"size_bytes,omitempty"`
	TransferredBytes int64  `json:"transferred_bytes,omitempty"`
	RateBPS          int64  `json:"rate_bps,omitempty"`
	TransferID       string `json:"transfer_id,omitempty"`
	SourceNodeUUID   string `json:"source_node_uuid,omitempty"`
	Source           string `json:"source,omitempty"`
	Message          string `json:"message,omitempty"`
	ImageID          string `json:"image_id,omitempty"`
	// TransferErrorCode is the code of a peer copy's failure the target
	// reports (IsPeerTargetErrorCode); message is its English fallback.
	TransferErrorCode string `json:"transfer_error_code,omitempty"`
}
