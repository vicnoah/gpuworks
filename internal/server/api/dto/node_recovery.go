package dto

// NodeRecoveryOutcome answers POST /nodes/{uuid}/recovery/probe: one recovery
// round of the node. A round that did nothing names why with SkippedCode
// (messages.RecoverySkipped*); one that failed names the failure with
// ErrorCode, the same code recorded on the node. SkippedReason and Error are
// their English text. The keys and their order are the wire contract the
// round's domain record (recovery.Outcome) was sent with before this type
// existed; the app copies that record into it field by field.
type NodeRecoveryOutcome struct {
	NodeUUID      string            `json:"node_uuid"`
	Phase         string            `json:"phase,omitempty"`
	Action        string            `json:"action"`
	Probe         NodeRecoveryProbe `json:"probe"`
	Recovered     bool              `json:"recovered"`
	SkippedCode   string            `json:"skipped_code,omitempty"`
	SkippedReason string            `json:"skipped_reason,omitempty"`
	ErrorCode     string            `json:"error_code,omitempty"`
	Error         string            `json:"error,omitempty"`
}

// NodeRecoveryProbe is what the round's SSH probe of the node found.
// ForeignServerURL is set when the node's active agent unit points at another
// server.
type NodeRecoveryProbe struct {
	Reachable        bool   `json:"reachable"`
	AgentRunning     bool   `json:"agent_running"`
	AgentInstalled   bool   `json:"agent_installed"`
	ForeignServerURL string `json:"foreign_server_url,omitempty"`
	Detail           string `json:"detail,omitempty"`
}
