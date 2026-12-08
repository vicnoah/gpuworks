package dto

// DeploymentCandidates is GET /deployments/{id}/candidates: every node of
// the cluster as the deployment's next replica sees it, read live. Counts
// cover the whole cluster and add up to Nodes; Items is one page of it, in the
// order replicas try nodes (candidates by rank, then unmet, then offline),
// filtered by ?status=.
type DeploymentCandidates struct {
	Nodes int `json:"nodes"`
	// Counts are by status: room, busy, unmet, offline.
	Counts map[string]int `json:"counts"`
	// UnmetByKey counts unmet nodes by the requirement they fail first.
	UnmetByKey map[string]int        `json:"unmet_by_key"`
	Strategy   string                `json:"placement_strategy"`
	Total      int                   `json:"total"`
	Offset     int                   `json:"offset"`
	Limit      int                   `json:"limit"`
	Items      []DeploymentCandidate `json:"items"`
}

// DeploymentCandidate is one node in DeploymentCandidates.
type DeploymentCandidate struct {
	UUID   string `json:"uuid"`
	Name   string `json:"name"`
	Status string `json:"status"`
	// Rank is the order replicas try candidates in (1 is first); omitted for
	// a node that is not a candidate.
	Rank int `json:"rank,omitempty"`
	// Detail says which requirement an unmet node fails.
	Detail string `json:"detail,omitempty"`
	// Reason is the structured refusal of an unmet node whose accelerators
	// cannot run the deployment, rendered by the client from its code.
	Reason   *ScheduleReason `json:"reason,omitempty"`
	Replicas int             `json:"replicas"`
	FreeGPUs int             `json:"free_gpus"`
	GPUs     int             `json:"gpus"`
	// Model is present, fetching or absent.
	Model string `json:"model"`
}
