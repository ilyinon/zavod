package contract

// WorkspaceRequest is a trusted, local execution manifest. The issue can
// select configured components, never provide a command, path or credential.
type WorkspaceRequest struct {
	SavedModelID string          `json:"saved_model_id,omitempty"`
	OperationID  string          `json:"operation_id"`
	Key          string          `json:"key"`
	Task         string          `json:"task_text,omitempty"`
	Sources      *Sources        `json:"sources,omitempty"`
	Publish      bool            `json:"publish"`
	Parallelism  int             `json:"parallelism"`
	Components   []Component     `json:"components"`
	Checks       WorkspaceChecks `json:"checks"`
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
	RecoveryBlocks  map[string]string `json:"recovery_blocks,omitempty"`
	ClosedMRs       map[string]bool   `json:"closed_mrs,omitempty"`
	SuspendedStatus string            `json:"suspended_status,omitempty"`
	BlockedSets     map[string]string `json:"blocked_sets,omitempty"`
	Key             string            `json:"key"`
	Plan            string            `json:"plan"`
	Status          string            `json:"status"`
	Checks          WorkspaceChecks   `json:"checks"`
	Evidence        []string          `json:"artifacts,omitempty"`
	Verified        string            `json:"verified_set,omitempty"`
	Message         string            `json:"message,omitempty"`
}

// Older controllers stored only closed peers.
func (w *WorkspaceRun) Recovering() bool {
	return w.Status == "reopening" || w.SuspendedStatus == "reopening" || len(w.ClosedMRs) > 0 || len(w.RecoveryBlocks) > 0
}

func (w *WorkspaceRun) RecoveryBlocked(name string) bool {
	return w.ClosedMRs[name] || w.RecoveryBlocks[name] != ""
}

type WorkspaceSuspension struct {
	Status string `json:"status"`
	Stop   *Stop  `json:"stop,omitempty"`
}

type Member struct {
	Suspended       *WorkspaceSuspension `json:"suspended,omitempty"`
	Merged          bool                 `json:"merged,omitempty"`
	Name            string               `json:"name"`
	Depends         []string             `json:"depends_on,omitempty"`
	Lead            bool                 `json:"lead,omitempty"`
	Approved        string               `json:"approved,omitempty"`
	Plan            string               `json:"plan"`
	UpstreamVersion string               `json:"upstream_version,omitempty"`
	Upstream        string               `json:"upstream,omitempty"`
}
