package contract

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

var Reviewers = []string{"review_correctness", "review_compatibility", "review_minimalism", "review_consistency"}
var Roles = append([]string{"planner", "author", "adjudicator", "diagnostician"}, Reviewers...)

func ID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func Hash(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }
func Digest(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return Hash(data)
}
func Now() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func ValidID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return false
	}
	_, err := hex.DecodeString(strings.ReplaceAll(value, "-", ""))
	return err == nil
}

type Error struct {
	Code        string `json:"code"`
	Message     string `json:"message"`
	Retryable   bool   `json:"retryable"`
	Details     any    `json:"details,omitempty"`
	OperationID string `json:"operation_id,omitempty"`
}

func (e *Error) Error() string        { return e.Message }
func Fail(code, message string) error { return &Error{Code: code, Message: message} }

type Budget struct {
	Limit    int `json:"limit"`
	Consumed int `json:"consumed"`
}
type Stop struct {
	Category     string        `json:"category"`
	Message      string        `json:"message"`
	JobID        string        `json:"job_id,omitempty"`
	Budget       string        `json:"budget,omitempty"`
	ConnectionID string        `json:"connection_id,omitempty"`
	ReviewSource *ReviewSource `json:"review_source,omitempty"`
}
type ReviewSource struct {
	Stage string     `json:"stage"`
	Round int        `json:"round"`
	Mode  ReviewMode `json:"mode"`
}
type Artifact struct {
	ID    string `json:"id"`
	RunID string `json:"run_id"`
	JobID string `json:"job_id,omitempty"`
	Kind  string `json:"kind"`
	Path  string `json:"path"`
	Hash  string `json:"sha256"`
	Size  int64  `json:"size"`
}
type Gate struct {
	ReviewedNotes string   `json:"reviewed_notes,omitempty"`
	Kind          string   `json:"kind"`
	Target        string   `json:"target"`
	SHA           string   `json:"sha"`
	Artifacts     []string `json:"artifact_ids"`
	ObservedAt    string   `json:"observed_at"`
}
type Ref struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Symbol string `json:"symbol"`
}
type Finding struct {
	Check        string `json:"check,omitempty"`
	ID           string `json:"id,omitempty"`
	Reviewer     string `json:"reviewer,omitempty"`
	Title        string `json:"title"`
	Severity     string `json:"severity"`
	Location     string `json:"location"`
	Scenario     string `json:"scenario"`
	Impact       string `json:"impact"`
	Evidence     string `json:"evidence"`
	SuggestedFix string `json:"suggested_fix"`
	Origin       string `json:"origin"`
	ScopeReason  string `json:"scope_reason"`
}
type Decision struct {
	Severity        string `json:"severity,omitempty"`
	Origin          string `json:"origin,omitempty"`
	Counterargument string `json:"counterargument,omitempty"`
	Level           string `json:"evidence_level,omitempty"`
	Refs            []Ref  `json:"refs,omitempty"`
	TestArtifact    string `json:"test_artifact_id,omitempty"`
	FindingID       string `json:"finding_id"`
	Verdict         string `json:"verdict"`
	Evidence        string `json:"evidence"`
}
type Usage struct {
	Input   int64 `json:"input_tokens"`
	Cached  int64 `json:"cached_input_tokens"`
	Output  int64 `json:"output_tokens"`
	Turns   int   `json:"turns"`
	Missing int   `json:"missing_turns"`
}
type Job struct {
	UsedModel    *Model `json:"used_model,omitempty"`
	Usage        *Usage `json:"usage,omitempty"`
	ID           string `json:"id"`
	RunID        string `json:"run_id"`
	Kind         string `json:"kind"`
	Role         string `json:"role"`
	Target       string `json:"target"`
	Round        int    `json:"round"`
	Status       string `json:"status"`
	Attempts     int    `json:"attempts"`
	AttemptLimit int    `json:"attempt_limit"`
	AttemptID    string `json:"attempt_id"`
	ArtifactID   string `json:"artifact_id,omitempty"`
	Error        string `json:"error,omitempty"`
	Reusable     bool   `json:"reusable"`
	StartedAt    string `json:"started_at"`
	FinishedAt   string `json:"finished_at,omitempty"`
}
type JobEvidence struct {
	ProjectID  int      `json:"project_id"`
	PipelineID int      `json:"pipeline_id"`
	BridgePath []string `json:"bridge_path"`
	JobID      int      `json:"job_id"`
	Name       string   `json:"name"`
	Status     string   `json:"status"`
	Reason     string   `json:"failure_reason,omitempty"`
	FailedStep string   `json:"failed_step,omitempty"`
	Optional   bool     `json:"allow_failure,omitempty"`
}

// DeliveryTime keeps the original cutoff across read-only observations.
// Older runs only stored a publication gate or the last CI observation.
func (r Run) DeliveryTime() string {
	p := r.Publication
	if p == nil {
		return ""
	}
	if p.DeliveredAt != "" {
		return p.DeliveredAt
	}
	if gate := r.Gates["publication"]; gate.SHA == p.CandidateSHA && gate.ObservedAt != "" {
		return gate.ObservedAt
	}
	return p.ObservedAt
}

type Publication struct {
	ReadyPending      bool                   `json:"ready_pending,omitempty"`
	PriorDelivery     string                 `json:"prior_delivery,omitempty"`
	DeliveredAt       string                 `json:"delivered_at,omitempty"`
	Evidence          map[string]JobEvidence `json:"job_evidence,omitempty"`
	Outcome           string                 `json:"ci_outcome,omitempty"`
	MergeStatus       string                 `json:"merge_status,omitempty"`
	StaleReason       string                 `json:"stale_reason,omitempty"`
	OperationID       string                 `json:"operation_id"`
	UserID            int                    `json:"user_id"`
	MRIID             int                    `json:"mr_iid"`
	MRURL             string                 `json:"mr_url"`
	PipelineID        int                    `json:"pipeline_id"`
	PipelineSHA       string                 `json:"pipeline_sha"`
	TargetSHA         string                 `json:"target_sha"`
	Status            string                 `json:"status"`
	Ready             bool                   `json:"ready"`
	ObservedAt        string                 `json:"observed_at"`
	Jobs              map[string]string      `json:"jobs"`
	CandidateSHA      string                 `json:"candidate_sha"`
	ExpectedRemoteSHA string                 `json:"expected_remote_sha"`
}
type ReviewMode string

const (
	ReviewStrict   ReviewMode = "strict"
	ReviewStandard ReviewMode = "standard"
)

func (mode ReviewMode) Valid() bool {
	return mode == ReviewStrict || mode == ReviewStandard
}

func (mode ReviewMode) Blocks(finding Finding, decision Decision) bool {
	if decision.Origin != "" {
		finding.Origin = decision.Origin
	}
	if decision.Severity != "" {
		finding.Severity = decision.Severity
	}
	if finding.Origin == "preexisting_unrelated" {
		return false
	}
	if mode == ReviewStrict {
		return decision.Verdict == "confirmed" || decision.Verdict == "minor"
	}
	return decision.Verdict == "confirmed" && finding.Severity == "major"
}

type Probe struct {
	FindingID string `json:"finding_id"`
	Artifact  string `json:"artifact_id"`
}
type DiffStats struct {
	SHA       string `json:"candidate_sha"`
	Files     int    `json:"files"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Binary    int    `json:"binary_files"`
}

type Resolution struct {
	Finding     Finding  `json:"finding"`
	Decision    Decision `json:"decision"`
	Stage       string   `json:"stage"`
	FirstTarget string   `json:"first_target"`
	LastTarget  string   `json:"last_target"`
	Evidence    string   `json:"artifact_id"`
	Status      string   `json:"status"`
}

func (v Resolution) Pending() bool { return v.Status == "open" || v.Status == "fix_attempted" }

type Clock struct {
	Active int64  `json:"active_ms"`
	CI     int64  `json:"ci_ms"`
	Human  int64  `json:"human_ms"`
	Queue  int64  `json:"queue_ms"`
	Since  int64  `json:"since_ms"`
	State  string `json:"state"`
}

func (c Clock) At(now int64) Clock {
	if c.Since > 0 {
		elapsed := max(int64(0), now-c.Since)
		switch c.State {
		case "active":
			c.Active += elapsed
		case "human":
			c.Human += elapsed
		case "ci":
			c.CI += elapsed
		case "queue":
			c.Queue += elapsed
		}
	}
	c.Since = now
	return c
}

type Sync struct {
	Base      string `json:"base"`
	Candidate string `json:"candidate"`
}
type Run struct {
	Member                *Member               `json:"member,omitempty"`
	Prepared              bool                  `json:"prepared,omitempty"`
	FeedbackOperation     string                `json:"feedback_operation,omitempty"`
	CancelOperation       string                `json:"cancel_operation,omitempty"`
	JiraRoute             string                `json:"jira_route,omitempty"`
	Scheduled             bool                  `json:"scheduled,omitempty"`
	Sync                  *Sync                 `json:"target_sync,omitempty"`
	Revisions             int                   `json:"input_revisions,omitempty"`
	Clock                 Clock                 `json:"clock"`
	Interventions         int                   `json:"interventions,omitempty"`
	Reopened              int                   `json:"reopened,omitempty"`
	NoProgress            int                   `json:"no_progress,omitempty"`
	InfraRetries          int                   `json:"infra_retries,omitempty"`
	CIProblem             string                `json:"ci_problem,omitempty"`
	CIObservations        int                   `json:"ci_observations,omitempty"`
	RegressionProof       string                `json:"regression_proof,omitempty"`
	Ledger                map[string]Resolution `json:"finding_ledger,omitempty"`
	DiffStats             *DiffStats            `json:"diff_stats,omitempty"`
	Bugfix                bool                  `json:"bugfix,omitempty"`
	FeedbackSource        string                `json:"feedback_source,omitempty"`
	AuthorArtifact        string                `json:"author_artifact,omitempty"`
	RecheckPlan           bool                  `json:"recheck_plan,omitempty"`
	Documents             []Document            `json:"documents,omitempty"`
	FeedbackRounds        int                   `json:"feedback_rounds,omitempty"`
	Notes                 []Note                `json:"review_notes,omitempty"`
	NextPoll              int64                 `json:"next_poll_at_ms,omitempty"`
	Backoff               int                   `json:"ci_backoff_seconds,omitempty"`
	CIRepairs             int                   `json:"ci_repairs,omitempty"`
	PlannerArtifact       string                `json:"planner_artifact,omitempty"`
	Route                 string                `json:"effective_route,omitempty"`
	Probes                []Probe               `json:"probes,omitempty"`
	RefreshOnly           bool                  `json:"refresh_only,omitempty"`
	LastCIFailure         string                `json:"last_ci_failure,omitempty"`
	CIDeadline            int64                 `json:"ci_deadline_ms,omitempty"`
	ID                    string                `json:"id"`
	Key                   string                `json:"key"`
	Repo                  string                `json:"repo"`
	Branch                string                `json:"branch"`
	BaseSHA               string                `json:"base_sha"`
	CandidateSHA          string                `json:"candidate_sha"`
	Task                  string                `json:"task_text"`
	ReviewMode            ReviewMode            `json:"review_mode,omitempty"`
	Profile               Profile               `json:"profile"`
	Phase                 string                `json:"phase"`
	Status                string                `json:"status"`
	Revision              int64                 `json:"revision"`
	InputVersion          string                `json:"input_version"`
	InputArtifacts        []string              `json:"input_artifacts"`
	Budgets               map[string]Budget     `json:"budgets"`
	Gates                 map[string]Gate       `json:"gates"`
	Stop                  *Stop                 `json:"stop"`
	AllowedActions        []string              `json:"allowed_actions"`
	Plan                  string                `json:"plan"`
	PlanVersion           string                `json:"plan_version"`
	Feedback              string                `json:"feedback"`
	Findings              []Finding             `json:"findings"`
	Decisions             []Decision            `json:"decisions"`
	CheckRetainedChanges  bool                  `json:"check_retained_changes,omitempty"`
	CheckFailure          string                `json:"check_failure,omitempty"`
	LastReviewFingerprint string                `json:"last_review_fingerprint,omitempty"`
	UnchangedReviews      int                   `json:"unchanged_reviews"`
	PlanRound             int                   `json:"plan_round"`
	CodeRound             int                   `json:"code_round"`
	CheckCycle            int                   `json:"check_cycle"`
	Publish               bool                  `json:"publish"`
	Publication           *Publication          `json:"publication"`
	BatchID               string                `json:"batch_id,omitempty"`
	Resources             []string              `json:"resources"`
	Isolated              bool                  `json:"isolated"`
	VerifiedAt            string                `json:"verified_at,omitempty"`
	CreatedAt             string                `json:"created_at"`
	UpdatedAt             string                `json:"updated_at"`
}

func (r *Run) Actions() {
	r.AllowedActions = []string{}
	if r.Member != nil {
		jointBudget := r.Member.Lead && (r.Status == "workspace_local" || r.Status == "workspace_ci") && r.Stop != nil && r.Stop.Category == "budget_exhausted"
		if r.Member.Merged {
			if jointBudget {
				r.AllowedActions = []string{"extend"}
			}
			return
		}
		if r.Status == "cancelled" && r.Member.Suspended != nil {
			if r.Publication == nil || !r.Publication.ReadyPending {
				r.AllowedActions = []string{"resume"}
			}
			return
		}
		switch r.Status {
		case "workspace_blocked":
			r.AllowedActions = []string{"cancel"}
			return
		case "workspace_local", "workspace_ci":
			if r.Publication == nil || !r.Publication.ReadyPending {
				r.AllowedActions = []string{"answer", "cancel", "revalidate"}
				if jointBudget {
					r.AllowedActions = append(r.AllowedActions, "extend")
				}
			}
			return
		case "verified_local", "delivered":
			if r.Status == "delivered" && len(r.Profile.Forge().ReviewerIDs) > 0 {
				r.AllowedActions = []string{"feedback"}
			}
			return
		}
	}
	if r.Status == "cancelled" && r.Stop != nil && r.Stop.Category == "merged_target" {
		return
	}
	if r.Status == "cancelled" && r.Publication != nil && r.Publication.ReadyPending {
		// Recovery owns the MR until the cancellation is confirmed.
		return
	}
	switch r.Status {
	case "queued", "running":
		r.AllowedActions = []string{"cancel"}
	case "attention_required", "interrupted", "cancelled":
		r.AllowedActions = []string{"resume", "answer", "cancel"}
		if r.Stop != nil && r.Stop.Category == "manual_acceptance" {
			r.AllowedActions = []string{"accept", "answer", "cancel"}
		}
		if r.Stop != nil && r.Stop.Category == "budget_exhausted" {
			r.AllowedActions = []string{"extend", "answer", "cancel"}
		}
		if r.Stop != nil && r.Stop.Category == "human_plan_approval" {
			r.AllowedActions = []string{"approve_plan", "answer", "cancel"}
		}
		if r.Stop != nil && r.Stop.Category == "clarification_required" {
			r.AllowedActions = []string{"answer", "cancel"}
			if r.Phase == "implement" && (!r.Bugfix || r.RegressionProof != "") {
				r.AllowedActions = append([]string{"check_changes"}, r.AllowedActions...)
			}
		}
	case "verified_local":
		r.AllowedActions = []string{"answer", "revalidate", "re_review"}
		if r.Profile.Forge() != nil {
			r.AllowedActions = []string{"publish", "answer", "revalidate", "re_review"}
		}
	case "delivered":
		r.AllowedActions = []string{"refresh_remote", "revalidate", "re_review"}
		if r.Profile.Forge() != nil && len(r.Profile.Forge().ReviewerIDs) > 0 && r.Publication != nil && r.Publication.MRIID > 0 {
			r.AllowedActions = append(r.AllowedActions, "feedback")
		}
	}
	switch r.Status {
	case "queued", "running", "attention_required", "interrupted":
		switch r.Phase {
		case "prepare", "plan", "plan_review", "implement", "checks", "code_review":
			r.AllowedActions = append(r.AllowedActions, "set_review_mode")
		}
	}

}

type CreateRun struct {
	SavedModelID string     `json:"saved_model_id,omitempty"`
	ImportJira   bool       `json:"import_jira,omitempty"`
	Issue        int        `json:"github_issue,omitempty"`
	Bugfix       bool       `json:"bugfix,omitempty"`
	Documents    []Document `json:"documents,omitempty"`
	OperationID  string     `json:"operation_id"`
	Key          string     `json:"key"`
	Repo         string     `json:"repo"`
	Base         string     `json:"base"`
	Task         string     `json:"task_text"`
	TaskSource   string     `json:"task_source_label"`
	Profile      Profile    `json:"profile"`
	Branch       string     `json:"branch,omitempty"`
	Publish      bool       `json:"publish"`
	ReviewMode   ReviewMode `json:"review_mode,omitempty"`
}
type BudgetExtension struct {
	Budget string `json:"budget"`
	Add    int    `json:"add"`
	JobID  string `json:"job_id,omitempty"`
}
type Action struct {
	OperationID      string `json:"operation_id"`
	ExpectedRevision int64  `json:"expected_revision"`
	Action           string `json:"action"`
	Params           struct {
		Criterion   string            `json:"criterion,omitempty"`
		Candidate   string            `json:"candidate_sha,omitempty"`
		Reason      string            `json:"reason,omitempty"`
		MemoryPaths []string          `json:"memory_paths,omitempty"`
		MemoryKind  string            `json:"memory_kind,omitempty"`
		Text        string            `json:"text,omitempty"`
		SourceLabel string            `json:"source_label,omitempty"`
		Budget      string            `json:"budget,omitempty"`
		Add         int               `json:"add,omitempty"`
		JobID       string            `json:"job_id,omitempty"`
		PlanVersion string            `json:"plan_version,omitempty"`
		ReviewMode  ReviewMode        `json:"review_mode,omitempty"`
		Extensions  []BudgetExtension `json:"extensions,omitempty"`
	} `json:"params"`
}
type Receipt struct {
	OperationID string  `json:"operation_id"`
	Accepted    bool    `json:"accepted"`
	RunID       string  `json:"run_id,omitempty"`
	BatchID     string  `json:"batch_id,omitempty"`
	Revision    int64   `json:"revision"`
	Run         *Run    `json:"run,omitempty"`
	Action      *Action `json:"action,omitempty"`
}
type Event struct {
	ProjectID     string          `json:"project_id,omitempty"`
	SchemaVersion int             `json:"schema_version"`
	Sequence      int64           `json:"sequence"`
	Type          string          `json:"type"`
	RunID         string          `json:"run_id,omitempty"`
	BatchID       string          `json:"batch_id,omitempty"`
	Revision      int64           `json:"revision"`
	OccurredAt    string          `json:"occurred_at"`
	Data          json.RawMessage `json:"data"`
}
type Snapshot struct {
	Tasks    []ProjectTask `json:"tasks,omitempty"`
	Sequence int64         `json:"sequence"`
	Runs     []Run         `json:"runs"`
	Batches  []Batch       `json:"batches"`
}
type Batch struct {
	Workspace   *WorkspaceRun `json:"workspace,omitempty"`
	ID          string        `json:"id"`
	Title       string        `json:"title"`
	Revision    int64         `json:"revision"`
	Paused      bool          `json:"paused"`
	Parallelism int           `json:"parallelism"`
	RunIDs      []string      `json:"run_ids"`
	CreatedAt   string        `json:"created_at"`
}
type BatchRequest struct {
	OperationID    string `json:"operation_id"`
	SchemaVersion  int    `json:"schema_version"`
	Title          string `json:"title"`
	Parallelism    int    `json:"parallelism"`
	RepositoryMode string `json:"repository_mode"`
	Tasks          []struct {
		Key       string   `json:"key"`
		Repo      string   `json:"repo"`
		Base      string   `json:"base"`
		Task      string   `json:"task"`
		Bugfix    bool     `json:"bugfix,omitempty"`
		Profile   string   `json:"profile"`
		Publish   bool     `json:"publish"`
		Resources []string `json:"resources"`
	} `json:"tasks"`
}
