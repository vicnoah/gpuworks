package dto

// ModelBatchDeleteRequest is POST /api/v1/models/batch-delete's body. Its
// scope is either IDs (the selection or the current page) or Filter (the
// current filter results, which the server evaluates again) with
// ExpectedTotal, the number of models the user confirmed
// (docs/dev/batch-operations.md).
type ModelBatchDeleteRequest struct {
	IDs           []uint           `json:"ids,omitempty"`
	Filter        *ModelListFilter `json:"filter,omitempty"`
	ExpectedTotal *int             `json:"expected_total,omitempty"`
	// DeleteStoppedDeployments is DELETE /models/{id}'s
	// delete_stopped_deployments, for every model of the batch.
	DeleteStoppedDeployments bool `json:"delete_stopped_deployments,omitempty"`
}

// ModelListFilter is GET /api/v1/models's filters, with the same names and
// meanings as its query parameters.
type ModelListFilter struct {
	Q         string   `json:"q,omitempty"`
	Source    []string `json:"source,omitempty"`
	Operation []string `json:"operation,omitempty"`
	SourceID  []string `json:"source_id,omitempty"`
}

// Model batch deletion item statuses.
const (
	ModelBatchDeleted  = "deleted"
	ModelBatchNotFound = "not_found"
	ModelBatchFailed   = "failed"
)

// ModelBatchDeleteResult is what a batch deletion did to each model, in
// ascending id order, and how many of each status there are.
type ModelBatchDeleteResult struct {
	Total    int                    `json:"total"`
	Deleted  int                    `json:"deleted"`
	NotFound int                    `json:"not_found"`
	Failed   int                    `json:"failed"`
	Items    []ModelBatchDeleteItem `json:"items"`
}

// ModelBatchDeleteItem is one model's outcome. A failed one carries, beside
// its status, the code, params and English message DELETE /models/{id}
// refuses it with.
type ModelBatchDeleteItem struct {
	ID     uint   `json:"id"`
	Name   string `json:"name,omitempty"`
	Status string `json:"status"`
	*ProductMessage
	// DeletedDeployments are the stopped deployments of the caller's
	// tenant deleted with it.
	DeletedDeployments []ModelDeploymentRef `json:"deleted_deployments,omitempty"`
	// DeletedOtherTenants counts the stopped deployments of other tenants
	// deleted with it, which only a platform administrator may (ADR 0099
	// decision 7); sent only when there are any.
	DeletedOtherTenants int `json:"deleted_other_tenants,omitempty"`
}

// ModelDeploymentRef names a deployment of a model.
type ModelDeploymentRef struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}
