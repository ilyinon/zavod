package contract

// Project contains trusted, reusable configuration. No task or publication
// authorization is inherited from an uploaded workspace manifest.
type Project struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Mode      string            `json:"mode"`
	Repo      string            `json:"repo,omitempty"`
	Base      string            `json:"base,omitempty"`
	Profile   *Profile          `json:"profile,omitempty"`
	Workspace *WorkspaceRequest `json:"workspace,omitempty"`
}

type ProjectSummary struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Mode       string   `json:"mode"`
	Repo       string   `json:"repo,omitempty"`
	Base       string   `json:"base,omitempty"`
	Components []string `json:"components,omitempty"`
	Jira       bool     `json:"jira"`
	Forge      string   `json:"forge,omitempty"`
	HasProfile bool     `json:"has_profile"`
	Regression bool     `json:"regression"`
	TaskCount  int      `json:"task_count"`
}

func (p Project) Summary() ProjectSummary {
	x := ProjectSummary{ID: p.ID, Name: p.Name, Mode: p.Mode, Repo: p.Repo, Base: p.Base, Jira: p.Mode == "project", HasProfile: p.Profile != nil || p.Workspace != nil}
	if p.Workspace != nil {
		x.Jira = p.Workspace.Sources != nil
		x.Forge = "GitLab"
		for _, c := range p.Workspace.Components {
			x.Components = append(x.Components, c.Name)
		}
	} else if p.Profile != nil {
		x.Regression = p.Profile.RegressionImage != ""
		if p.Profile.GitHub != nil {
			x.Forge = "GitHub"
		} else if p.Profile.GitLab != nil {
			x.Forge = "GitLab"
		}
	}
	return x
}

type TaskInput struct {
	ID    string `json:"id"`
	Key   string `json:"key"`
	Text  string `json:"task_text,omitempty"`
	Issue int    `json:"github_issue,omitempty"`
}

type ProjectTask struct {
	TaskInput
	RunID   string `json:"run_id,omitempty"`
	BatchID string `json:"batch_id,omitempty"`
}

type StartTask struct {
	SavedModelID string     `json:"saved_model_id,omitempty"`
	ReviewMode   ReviewMode `json:"review_mode,omitempty"`
	Bugfix       bool       `json:"bugfix,omitempty"`
	Publish      bool       `json:"publish,omitempty"`
}
