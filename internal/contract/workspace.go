package contract

// WorkspaceRequest is a trusted, local execution manifest. The issue can
// select configured components, never provide a command, path or credential.
type WorkspaceRequest struct {
	OperationID string          `json:"operation_id"`
	Key         string          `json:"key"`
	Task        string          `json:"task_text,omitempty"`
	Sources     *Sources        `json:"sources,omitempty"`
	Publish     bool            `json:"publish"`
	Parallelism int             `json:"parallelism"`
	Components  []Component     `json:"components"`
	Checks      WorkspaceChecks `json:"checks"`
}
type Component struct {
	Name           string   `json:"name"`
	Repo           string   `json:"repo"`
	Base           string   `json:"base"`
	Profile        string   `json:"profile"`
	Responsibility string   `json:"responsibility"`
	Match          []string `json:"match,omitempty"`
	Depends        []string `json:"depends_on,omitempty"`
}
type WorkspaceChecks struct {
	Review        []string `json:"review,omitempty"`
	ReviewByModel bool     `json:"review_by_model,omitempty"`
	Contracts     []string `json:"contracts"`
	Integration   []string `json:"integration"`
}
type WorkspaceRun struct {
	BlockedSets map[string]string `json:"blocked_sets,omitempty"`
	Key         string            `json:"key"`
	Plan        string            `json:"plan"`
	Status      string            `json:"status"`
	Checks      WorkspaceChecks   `json:"checks"`
	Evidence    []string          `json:"artifacts,omitempty"`
	Verified    string            `json:"verified_set,omitempty"`
	Message     string            `json:"message,omitempty"`
}
type Member struct {
	Name     string   `json:"name"`
	Depends  []string `json:"depends_on,omitempty"`
	Lead     bool     `json:"lead,omitempty"`
	Approved string   `json:"approved,omitempty"`
	Plan     string   `json:"plan"`
	Upstream string   `json:"upstream,omitempty"`
}
