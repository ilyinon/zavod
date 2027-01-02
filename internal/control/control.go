package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"reviewloop/examples"
	"reviewloop/internal/contract"
	"reviewloop/internal/process"
	"reviewloop/internal/publication"
	"reviewloop/internal/review"
	runengine "reviewloop/internal/run"
	"reviewloop/internal/source"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

type active struct {
	cancel context.CancelFunc
	done   chan struct{}
	run    contract.Run
}
type Service struct {
	Store   *store.Store
	Engine  *runengine.Engine
	draftMu sync.Mutex
	mu      sync.Mutex
	active  map[string]active
	joint   map[string]active
	ctx     context.Context
	cancel  context.CancelFunc
	MaxRuns int
	Intake  *Intake
	Writers []source.WriteRoute
}

func New(ctx context.Context, s *store.Store) *Service {
	ctx, cancel := context.WithCancel(ctx)
	return &Service{Store: s, Engine: runengine.New(s), active: map[string]active{}, joint: map[string]active{}, ctx: ctx, cancel: cancel, MaxRuns: 2}
}
func (s *Service) Prepare(ctx context.Context, input contract.CreateRun) (contract.Run, []contract.Artifact, error) {
	var r contract.Run
	if strings.TrimSpace(input.Task) == "" || len(input.Task) > 1<<20 || !utf8.ValidString(input.Task) || utf8.RuneCountInString(input.Key) > 80 || strings.TrimSpace(input.Key) == "" || strings.ContainsRune(input.Key, 0) {
		return r, nil, contract.Fail("invalid_input", "требуются непустые key и UTF-8 task до 1 MiB")
	}
	if err := input.Profile.Validate(input.Publish); err != nil {
		return r, nil, contract.Fail("invalid_input", err.Error())
	}
	if input.Profile.RegressionImage != "" {
		if _, ok := input.Profile.Models["test_generator"]; !ok {
			input.Profile.Models = maps.Clone(input.Profile.Models)
			input.Profile.Models["test_generator"] = input.Profile.Models["adjudicator"]
		}
	}
	if input.ReviewMode == "" {
		input.ReviewMode = contract.ReviewStrict
	}
	if !input.ReviewMode.Valid() {
		return r, nil, contract.Fail("invalid_input", "review_mode должен быть strict или standard")
	}
	repo, sha, err := workspace.Resolve(ctx, input.Repo, input.Base)
	if err != nil {
		return r, nil, contract.Fail("invalid_input", err.Error())
	}
	r = contract.Run{ID: contract.ID(), Key: input.Key, Repo: repo, BaseSHA: sha, CandidateSHA: sha, Task: input.Task, Bugfix: input.Bugfix, Profile: input.Profile, ReviewMode: input.ReviewMode, Phase: "prepare", Status: "queued", Publish: input.Publish, CreatedAt: contract.Now(), Gates: map[string]contract.Gate{}, Budgets: map[string]contract.Budget{}, Findings: []contract.Finding{}, Decisions: []contract.Decision{}, Resources: []string{}, InputArtifacts: []string{}}
	if len(input.Documents) > 0 {
		if r.Profile.Sources == nil || len(input.Documents) < 1+len(r.Profile.Sources.Pages) || len(input.Documents) > 25 || !r.Profile.Sources.Related && !r.Profile.Sources.Discover && len(input.Documents) != 1+len(r.Profile.Sources.Pages) || input.Documents[0].Body != input.Task {
			return r, nil, contract.Fail("invalid_input", "invalid issue selection")
		}
		if len(r.Profile.Sources.AcceptanceFields) > 0 && slices.ContainsFunc(r.Profile.Criteria, func(c contract.Criterion) bool { return strings.HasPrefix(c.ID, "jira:") }) {
			return r, nil, contract.Fail("invalid_input", "jira: is reserved for imported criteria")
		}
		if err := r.Profile.BindAcceptance(input.Documents[0]); err != nil {
			return r, nil, contract.Fail("invalid_input", err.Error())
		}
		total := 0
		urls := map[string]bool{}
		for _, doc := range input.Documents {
			total += len(doc.Body)
			if total > 1<<20 || urls[doc.URL] || doc.URL == "" {
				return r, nil, contract.Fail("invalid_input", "duplicate or excessive input")
			}
			urls[doc.URL] = true
			if doc.Hash != contract.Hash([]byte(doc.Body)) || doc.ID == "" || doc.Updated == "" || len(doc.Body) > 1<<20 {
				return r, nil, contract.Fail("invalid_input", "invalid document")
			}
		}
		r.Documents = slices.Clone(input.Documents)
	}
	if r.Profile.Sources != nil && r.Profile.Sources.Writeback {
		for _, w := range s.Writers {
			if w.Matches(r) {
				if r.JiraRoute != "" {
					return r, nil, contract.Fail("invalid_input", "ambiguous Jira write route")
				}
				r.JiraRoute = contract.Digest(w)
			}
		}
		if r.JiraRoute == "" {
			return r, nil, contract.Fail("invalid_input", "writeback requires a matching --jira-writes route and separate credentials")
		}
	}
	r.Branch = input.Branch
	if r.Branch == "" {
		r.Branch = "reviewloop/" + r.ID
	}
	if _, err = workspace.Git(ctx, repo, "check-ref-format", "--branch", r.Branch); err != nil {
		return r, nil, err
	}
	for name, limit := range map[string]int{"plan_rounds": r.Profile.Limits.PlanRounds, "code_rounds": r.Profile.Limits.CodeRounds, "check_cycles": r.Profile.Limits.CheckCycles} {
		r.Budgets[name] = contract.Budget{Limit: limit}
	}
	rules, err := workspace.Rules(repo)
	if err != nil {
		return r, nil, err
	}
	skills, err := review.LoadTopics(input.Profile.SkillsDir, input.Profile.SkillTopics)
	if err != nil {
		return r, nil, err
	}
	frozen, _ := json.Marshal(skills)
	profile, _ := json.Marshal(r.Profile)
	inputs := []struct {
		kind string
		data []byte
	}{{"task", []byte(r.Task)}, {"profile", profile}, {"rules", []byte(rules)}, {"skills", frozen}}
	for i, doc := range r.Documents {
		r.Documents[i].Body = ""
		data, _ := json.Marshal(doc)
		inputs = append(inputs, struct {
			kind string
			data []byte
		}{"source:" + doc.URL, data})
	}
	facts, err := s.Store.Recall(ctx, r, r.Task)
	if err != nil {
		return r, nil, err
	}
	if len(facts) > 0 {
		data, _ := json.Marshal(facts)
		inputs = append(inputs, struct {
			kind string
			data []byte
		}{"memory", data})
	}
	for _, file := range r.Profile.ContextFiles {
		if !filepath.IsAbs(file) {
			return r, nil, fmt.Errorf("context_files должен содержать абсолютные пути")
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return r, nil, err
		}
		if len(data) > 1<<20 {
			return r, nil, fmt.Errorf("context file больше 1 MiB: %s", file)
		}
		inputs = append(inputs, struct {
			kind string
			data []byte
		}{"context:" + file, data})
	}
	var artifacts []contract.Artifact
	hashes := []string{sha}
	for _, input := range inputs {
		a, err := s.Store.File(r.ID, "", input.kind, input.data, nil)
		if err != nil {
			return r, nil, err
		}
		artifacts = append(artifacts, a)
		hashes = append(hashes, a.Hash)
		r.InputArtifacts = append(r.InputArtifacts, a.ID)
	}
	if r.Bugfix {
		hashes = append(hashes, "bugfix")
	}
	r.InputVersion = contract.Digest(hashes)
	return r, artifacts, nil
}
func (s *Service) Create(ctx context.Context, input contract.CreateRun) (contract.Receipt, error) {
	digest := contract.Digest(input)
	old, err := s.Store.Receipt(ctx, input.OperationID, digest)
	if err != nil {
		return contract.Receipt{}, err
	}
	if old != nil {
		return *old, nil
	}
	if input.SavedModelID != "" {
		selected, err := s.Store.Model(ctx, input.SavedModelID)
		if err != nil {
			return contract.Receipt{}, err
		}
		if contract.Digest(input.Profile) == contract.Digest(contract.Profile{}) {
			if err = contract.Decode([]byte(examples.GoProfile), &input.Profile); err != nil {
				return contract.Receipt{}, err
			}
		}
		if err = selected.Bind(&input.Profile); err != nil {
			return contract.Receipt{}, err
		}
	}
	if input.ImportJira || input.Issue != 0 {
		if input.Task != "" || len(input.Documents) > 0 || input.ImportJira && input.Issue != 0 {
			return contract.Receipt{}, contract.Fail("invalid_input", "choose exactly one task source")
		}
		if err = input.Profile.Validate(input.Publish); err != nil {
			return contract.Receipt{}, err
		}
		if input.ImportJira {
			if input.Profile.Sources == nil {
				return contract.Receipt{}, contract.Fail("invalid_input", "missing sources")
			}
			input.Documents, err = source.Load(ctx, *input.Profile.Sources, input.Key)
			if err != nil {
				return contract.Receipt{}, err
			}
			input.Task = input.Documents[0].Body
		} else {
			input.Task, err = s.Engine.Publication.Issue(ctx, input.Profile, input.Issue)
			if err != nil {
				return contract.Receipt{}, err
			}
		}
	}
	r, artifacts, err := s.Prepare(ctx, input)
	if err != nil {
		return contract.Receipt{}, err
	}
	result, err := s.Store.Create(ctx, r, input.OperationID, digest, artifacts)
	if err != nil || result.RunID != r.ID {
		s.Store.DiscardUncommitted(r.ID)
	}
	return result, err
}
func (s *Service) Action(ctx context.Context, id string, a contract.Action) (contract.Receipt, error) {
	return s.action(ctx, id, a, false)
}
func (s *Service) action(ctx context.Context, id string, a contract.Action, auto bool) (contract.Receipt, error) {
	// Serialize cancellation with dispatch. Never look up a replacement worker
	// after the transaction commits. Replayed receipts skip the callback.
	if a.Action == "cancel" {
		s.mu.Lock()
	}
	var notes []contract.Note
	digest := contract.Digest(struct {
		ID     string
		Action contract.Action
	}{id, a})
	if a.Action == "feedback" {
		old, err := s.Store.Receipt(ctx, a.OperationID, digest)
		if err != nil {
			return contract.Receipt{}, err
		}
		if old != nil {
			return s.finishFeedback(ctx, *old, digest)
		}
		r, err := s.Store.Get(ctx, id)
		if err != nil {
			return contract.Receipt{}, err
		}
		if r.Revision != a.ExpectedRevision || !slices.Contains(r.AllowedActions, "feedback") {
			return contract.Receipt{}, contract.Fail("invalid_transition", "feedback unavailable for this revision")
		}
		notes, err = s.Engine.Publication.Feedback(ctx, r)
		if err != nil {
			return contract.Receipt{}, err
		}
	}
	applied := false
	result, err := s.Store.Apply(ctx, id, a, func(r *contract.Run, tx *sql.Tx) error {
		applied = true
		if !auto && a.Action != "refresh_remote" && a.Action != "remember" {
			r.Interventions++
		}
		if a.Action == "remember" {
			return s.Store.Remember(ctx, tx, *r, a.Params.MemoryKind, a.Params.MemoryPaths, process.Redact(a.Params.Text, workspace.Secrets(r.Profile)))
		}
		if !slices.Contains(r.AllowedActions, a.Action) {
			return contract.Fail("invalid_transition", "действие недоступно в текущем состоянии")
		}
		if r.Member != nil && (a.Action == "revalidate" || a.Action == "answer") {
			r.Member.Approved = ""
		}
		switch a.Action {
		case "accept":
			if a.Params.Candidate != r.CandidateSHA || r.CandidateSHA == "" || strings.TrimSpace(a.Params.Reason) == "" {
				return contract.Fail("invalid_input", "current SHA and evidence required")
			}
			i := slices.IndexFunc(r.Profile.Criteria, func(c contract.Criterion) bool { return c.Manual && c.ID == a.Params.Criterion })
			if i < 0 {
				return contract.Fail("invalid_input", "unknown manual criterion")
			}
			c := r.Profile.Criteria[i]
			data, _ := json.Marshal(map[string]any{"criterion": c, "sha": r.CandidateSHA, "evidence": a.Params.Reason})
			art, err := s.Store.File(id, "", "accept:"+c.ID, data, workspace.Secrets(r.Profile))
			if err != nil {
				return err
			}
			if err = s.Store.RegisterTx(ctx, tx, art); err != nil {
				return err
			}
			r.Gates[art.Kind] = contract.Gate{Kind: art.Kind, SHA: r.CandidateSHA, Target: contract.Digest(c), Artifacts: []string{art.ID}, ObservedAt: contract.Now()}
			r.Status = "queued"
			r.Stop = nil
		case "feedback":
			publication.ApplyFeedback(r, notes)
			if r.Member == nil && r.Status == "queued" {
				// Save the request and the Draft intent together. A stopped
				// or restarted worker must not leave the old head Ready.
				r.FeedbackOperation = a.OperationID
				r.Publication.ReadyPending = true
			}
		case "set_review_mode":
			if !a.Params.ReviewMode.Valid() {
				return contract.Fail("invalid_input", "review_mode должен быть strict или standard")
			}
			r.ReviewMode = a.Params.ReviewMode
		case "cancel":
			if strings.TrimSpace(a.Params.Reason) == "" {
				return contract.Fail("invalid_input", "нужна причина отмены")
			}
			r.NextPoll = 0
			if r.Publication != nil && r.Publication.ReadyPending {
				r.CancelOperation = a.OperationID
				r.Publication.Ready = false
			}
			r.Status = "cancelled"
			r.Stop = &contract.Stop{Category: "cancelled", Message: a.Params.Reason}
		case "resume":
			// Reacquire the repository after cancellation, including legacy waits.
			r.NextPoll = 0
			if r.Stop != nil && r.Stop.Category == "ci_timeout" {
				r.CIDeadline = 0
			}
			if strings.TrimSpace(a.Params.Reason) == "" {
				return contract.Fail("invalid_input", "нужна причина продолжения")
			}
			if r.Stop != nil && r.Stop.ConnectionID != "" {
				if err := s.Store.RestoreConnection(ctx, tx, r.Stop.ConnectionID); err != nil {
					return err
				}
			}
			if r.Stop != nil && r.Stop.Category == "environment_error" && r.CheckFailure != "" {
				if strings.HasPrefix(r.CheckFailure, "CI ") {
					r.Phase = "await_ci"
				}
				r.CheckFailure = ""
			}
			r.Status = "queued"
			r.Stop = nil
		case "check_changes":
			if strings.TrimSpace(a.Params.Reason) == "" {
				return contract.Fail("invalid_input", "нужна причина продолжения")
			}
			r.CheckRetainedChanges = true
			r.Status = "queued"
			r.Stop = nil
		case "answer":
			if len(r.InputArtifacts) == 0 {
				return contract.Fail("evidence_stale", "Missing task artifact")
			}
			if strings.TrimSpace(a.Params.Text) == "" || !utf8.ValidString(a.Params.Text) {
				return contract.Fail("invalid_input", "пустое уточнение")
			}
			r.RefreshOnly = false
			r.CIDeadline = 0
			if r.RegressionProof != "" {
				r.Probes = slices.DeleteFunc(r.Probes, func(p contract.Probe) bool { return p.Artifact == r.RegressionProof })
				r.RegressionProof = ""
			}
			r.Task += "\n\n## Уточнение\n" + a.Params.Text
			artifact, err := s.Store.File(r.ID, "", "task", []byte(r.Task), nil)
			if err != nil {
				return err
			}
			if err = s.Store.RegisterTx(ctx, tx, artifact); err != nil {
				return err
			}
			r.InputArtifacts[0] = artifact.ID
			r.InputVersion = contract.Digest([]string{r.InputVersion, a.Params.Text})
			r.Gates = map[string]contract.Gate{}
			r.Phase = "plan"
			if !r.Prepared {
				r.Phase = "prepare"
			}
			r.PlanRound = 0
			r.CodeRound = 0
			r.CheckFailure = ""
			r.CheckRetainedChanges = false
			r.Status = "queued"
			r.Stop = nil
		case "approve_plan":
			if a.Params.PlanVersion != r.PlanVersion {
				return contract.Fail("evidence_stale", "версия плана изменилась")
			}
			if _, ok := r.Gates["plan"]; !ok {
				return contract.Fail("evidence_stale", "план ещё не прошёл ревью")
			}
			r.Gates["human_plan"] = contract.Gate{Kind: "human_plan", Target: r.PlanVersion, ObservedAt: contract.Now()}
			r.Status = "queued"
			r.Stop = nil
		case "extend":
			if err := s.extendBudgets(ctx, tx, r, a); err != nil {
				return err
			}
			// The joint reviewer belongs to the coordinator. Extending its
			// budget must not dispatch the lead as a standalone worker.
			if r.Status != "workspace_local" && r.Status != "workspace_ci" {
				r.Status = "queued"
			}
			r.Stop = nil
		case "publish":
			if err := r.Profile.Validate(true); err != nil {
				return err
			}
			r.Publish = true
			r.Status = "queued"
			r.Phase = "publish"
		case "revalidate", "re_review":
			if a.Action == "re_review" && !s.Engine.ChecksCurrent(*r) {
				return contract.Fail("evidence_stale", "Сначала повторите локальные проверки")
			}
			r.RefreshOnly = false
			r.CIDeadline = 0
			r.Status = "queued"
			r.CodeRound = 0
			r.Phase = "code_review"
			if r.Publication != nil && r.Gates["publication"].SHA == r.CandidateSHA {
				r.Publication.DeliveredAt = r.DeliveryTime()
			}
			delete(r.Gates, "publication")
			delete(r.Gates, "code")
			if r.Publication != nil {
				r.Publication.Ready = false
				r.Publication.StaleReason = ""
			}
			if a.Action == "revalidate" {
				r.Phase = "checks"
				r.CheckCycle = 0
				r.CheckFailure = ""
				delete(r.Gates, "checks")
				// Legacy runs lack a durable setup receipt. An explicit
				// revalidation must re-establish it before trusting the plan.
				if !r.Prepared && r.Repo != "" {
					r.Phase = "prepare"
					r.Gates = map[string]contract.Gate{}
				}
			}
		case "refresh_remote":
			r.RefreshOnly = true
			r.Status = "queued"
			r.Phase = "verify_delivery"
		}
		return nil
	})
	// answer is only available on stopped runs. Execute settles any old
	// processes before starting queued work, including after resume.
	if a.Action == "feedback" && err == nil {
		return s.finishFeedback(ctx, result, digest)
	}
	if a.Action != "cancel" {
		return result, err
	}
	current, ok := s.active[id]
	// A lost commit acknowledgement must not leave a cancelled worker alive.
	// Dispatch is still locked, so this cannot target a replacement worker.
	if applied && err != nil {
		if saved, readErr := s.Store.Receipt(s.ctx, a.OperationID, digest); readErr == nil && saved != nil {
			result, err = *saved, nil
		}
	}
	var stopping []active
	if applied && err == nil {
		if ok {
			stopping = append(stopping, current)
		}
		if result.Run != nil && result.Run.Member != nil {
			batch := result.Run.BatchID
			if coordinator, running := s.joint[batch]; running {
				stopping = append(stopping, coordinator)
			}
			for other, worker := range s.active {
				if other != id && worker.run.BatchID == batch {
					stopping = append(stopping, worker)
				}
			}
		}
		for _, worker := range stopping {
			worker.cancel()
		}
	}
	s.mu.Unlock()
	if err != nil {
		return result, err
	}
	for _, worker := range stopping {
		select {
		case <-worker.done:
		case <-ctx.Done():
			return result, ctx.Err()
		}
	}
	if result.Run == nil || result.Run.CancelOperation != a.OperationID {
		return result, nil
	}
	// A replay may finish the original compensation, never cancel a later
	// worker. Wait for any active PUT before attempting a Draft readback.
	if !applied && ok {
		select {
		case <-current.done:
		case <-ctx.Done():
			return result, ctx.Err()
		}
	}
	s.draftMu.Lock()
	defer s.draftMu.Unlock()
	cur, err := s.Store.Get(ctx, id)
	if err != nil {
		return result, err
	}
	if cur.Status == "cancelled" && cur.CancelOperation == a.OperationID {
		if err = s.reconcileStoppedDraft(ctx, cur); err != nil {
			return result, err
		}
	}
	final, err := s.Store.Receipt(ctx, a.OperationID, digest)
	if err != nil {
		return result, err
	}
	if final == nil || final.Run == nil || final.Run.CancelOperation != "" {
		return result, contract.Fail("outcome_unknown", "Missing cancellation receipt")
	}
	return *final, nil
}

func (s *Service) extendBudgets(ctx context.Context, tx *sql.Tx, r *contract.Run, a contract.Action) error {
	extensions := a.Params.Extensions
	bulk := extensions != nil
	if bulk {
		if a.Params.Budget != "" || a.Params.Add != 0 || a.Params.JobID != "" {
			return contract.Fail("invalid_input", "используйте либо extensions, либо budget и add")
		}
	} else {
		extensions = []contract.BudgetExtension{{Budget: a.Params.Budget, Add: a.Params.Add, JobID: a.Params.JobID}}
	}
	seen := map[[2]string]bool{}
	for _, extension := range extensions {
		if extension.Add < 1 || extension.Add > 1000 {
			return contract.Fail("invalid_input", "прибавка должна быть от 1 до 1000")
		}
		key := [2]string{extension.Budget, extension.JobID}
		if seen[key] {
			return contract.Fail("invalid_input", "укажите каждый бюджет один раз")
		}
		seen[key] = true
		if extension.Budget == "provider_attempts" {
			if extension.JobID == "" {
				return contract.Fail("invalid_input", "нужен job_id")
			}
			if err := s.Store.ExtendJob(ctx, tx, r.ID, extension.JobID, extension.Add); err != nil {
				return err
			}
			continue
		}
		budget, ok := r.Budgets[extension.Budget]
		if !ok || extension.JobID != "" {
			return contract.Fail("invalid_input", "неверно указан бюджет запуска")
		}
		budget.Limit += extension.Add
		r.Budgets[extension.Budget] = budget
	}
	if (bulk || r.Status == "workspace_local" || r.Status == "workspace_ci") && (r.Stop == nil || !seen[[2]string{r.Stop.Budget, r.Stop.JobID}]) {
		return contract.Fail("invalid_input", "увеличьте лимит, который остановил запуск")
	}
	return nil
}

func (s *Service) CreateBatch(ctx context.Context, input contract.BatchRequest) (contract.Receipt, error) {
	digest := contract.Digest(input)
	old, err := s.Store.Receipt(ctx, input.OperationID, digest)
	if err != nil {
		return contract.Receipt{}, err
	}
	if old != nil {
		return *old, nil
	}
	if input.SchemaVersion != 1 || input.Parallelism < 1 || input.Parallelism > 100 || len(input.Tasks) == 0 || (input.RepositoryMode != "serial" && input.RepositoryMode != "isolated") {
		return contract.Receipt{}, contract.Fail("invalid_input", "неверный manifest batch")
	}
	b := contract.Batch{ID: contract.ID(), Title: input.Title, Revision: 1, Parallelism: input.Parallelism, RunIDs: []string{}, CreatedAt: contract.Now()}
	seen := map[string]bool{}
	runs := []contract.Run{}
	artifacts := []contract.Artifact{}
	for _, task := range input.Tasks {
		if seen[task.Key] {
			return contract.Receipt{}, contract.Fail("invalid_input", "повторный key batch")
		}
		seen[task.Key] = true
		data, err := os.ReadFile(task.Profile)
		if err != nil {
			return contract.Receipt{}, err
		}
		var profile contract.Profile
		if err = contract.Decode(data, &profile); err != nil {
			return contract.Receipt{}, err
		}
		profileDir, pathErr := filepath.Abs(filepath.Dir(task.Profile))
		if pathErr != nil {
			return contract.Receipt{}, pathErr
		}
		for i, file := range profile.ContextFiles {
			if !filepath.IsAbs(file) {
				profile.ContextFiles[i] = filepath.Join(profileDir, file)
			}
		}
		data, err = os.ReadFile(task.Task)
		if err != nil {
			return contract.Receipt{}, err
		}
		r, files, err := s.Prepare(ctx, contract.CreateRun{Key: task.Key, Repo: task.Repo, Base: task.Base, Task: string(data), Bugfix: task.Bugfix, Profile: profile, Publish: task.Publish})
		if err != nil {
			return contract.Receipt{}, err
		}
		r.BatchID = b.ID
		r.Resources = task.Resources
		r.Isolated = input.RepositoryMode == "isolated"
		runs = append(runs, r)
		artifacts = append(artifacts, files...)
		b.RunIDs = append(b.RunIDs, r.ID)
	}
	result, err := s.Store.CreateBatch(ctx, b, runs, artifacts, input.OperationID, digest)
	if err != nil || result.BatchID != b.ID {
		for _, run := range runs {
			s.Store.DiscardUncommitted(run.ID)
		}
	}
	return result, err
}

// Restore unfinished Ready transitions before dispatch, including runs
// interrupted by a controller crash and CI waits parked across a restart.
func (s *Service) recoverDrafts() {
	s.reconcileDrafts(true)
}

func (s *Service) retryDrafts() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.reconcileDrafts(false)
		}
	}
}

// Only retry the original intent. A replay must not affect a later delivery.
func (s *Service) finishFeedback(ctx context.Context, receipt contract.Receipt, digest string) (contract.Receipt, error) {
	if receipt.Run == nil || receipt.Run.FeedbackOperation == "" {
		return receipt, nil
	}
	s.draftMu.Lock()
	defer s.draftMu.Unlock()
	cur, err := s.Store.Get(ctx, receipt.RunID)
	if err != nil {
		return receipt, err
	}
	if cur.FeedbackOperation == receipt.OperationID && cur.Status == "queued" {
		if err = s.Engine.Publication.ReconcileDraft(ctx, cur.ID); err != nil {
			return receipt, err
		}
	}
	saved, err := s.Store.Receipt(ctx, receipt.OperationID, digest)
	if err != nil {
		return receipt, err
	}
	if saved == nil {
		return receipt, contract.Fail("outcome_unknown", "Missing feedback receipt")
	}
	return *saved, nil
}

func (s *Service) reconcileStoppedDraft(ctx context.Context, cur contract.Run) error {
	if cur.Member == nil {
		// A merged review target cannot be made Draft. Only retire the
		// intent after an exact, read-only identity and SHA check.
		if cur.Status == "cancelled" && cur.Publication != nil && cur.Publication.ReadyPending && cur.Publication.MRIID > 0 && cur.Profile.Forge() != nil {
			mr, err := s.Engine.Publication.CheckMerge(ctx, cur)
			if err != nil {
				return err
			}
			if mr.State == "merged" {
				return s.Store.Update(ctx, cur.ID, func(r *contract.Run) error {
					if r.Revision != cur.Revision {
						return contract.Fail("revision_conflict", "cancellation changed")
					}
					r.Publication.ReadyPending = false
					r.Publication.Ready = false
					r.Stop = &contract.Stop{Category: "merged_target", Message: "MR уже слит. Перенесите замечания в новую задачу."}
					return nil
				})
			}
		}
		return s.Engine.Publication.ReconcileDraft(ctx, cur.ID)
	}
	b, _, err := s.Store.Workspace(ctx, cur.BatchID)
	if err != nil {
		return err
	}
	// The coordinator owns active recovery, including parked conflicts.
	if b.Workspace.Status != "cancelled" && b.Workspace.Recovering() {
		return nil
	}
	return s.reconcilePeer(ctx, b, cur)
}

func (s *Service) reconcileDrafts(startup bool) {
	// Never roll back an active CI poll. At runtime only revisit stopped
	// runs. A queued poll may have survived a restart.
	rows, err := s.Store.DB.QueryContext(s.ctx, `SELECT id FROM runs WHERE
 json_extract(CAST(data AS TEXT),'$.status') IN ('cancelled','interrupted','attention_required', CASE WHEN ? OR json_extract(CAST(data AS TEXT),'$.feedback_operation') IS NOT NULL THEN 'queued' END)
 AND json_extract(CAST(data AS TEXT),'$.publication.ready_pending')=1`, startup)
	if err != nil {
		log.Printf("pending Draft lookup: %v", err)
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			log.Printf("pending Draft lookup: %v", err)
			break
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		log.Printf("pending Draft lookup: %v", err)
	}
	for _, id := range ids {
		if s.ctx.Err() != nil {
			return
		}
		s.draftMu.Lock()
		s.mu.Lock()
		_, active := s.active[id]
		s.mu.Unlock()
		if !active {
			cur, readErr := s.Store.Get(s.ctx, id)
			if readErr != nil {
				log.Printf("Draft recovery for %s failed: %v", id, readErr)
			} else if startup || cur.FeedbackOperation != "" || cur.Status == "cancelled" || cur.Status == "interrupted" || cur.Status == "attention_required" {
				err = s.reconcileStoppedDraft(s.ctx, cur)
				if err != nil {
					log.Printf("Draft recovery for %s failed: %v", id, err)
				}
			}
		}
		s.draftMu.Unlock()
	}
}

func (s *Service) Loop() {
	s.recoverDrafts()
	var background sync.WaitGroup
	background.Go(s.watchFeedback)
	background.Go(s.workspaceLoop)
	background.Go(s.retryDrafts)
	if len(s.Writers) > 0 {
		background.Go(s.jiraWorker)
	}
	if s.Intake != nil {
		background.Go(s.pollIntake)
	}
	defer background.Wait()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			s.Shutdown()
			return
		case <-ticker.C:
			s.schedule()
		}
	}
}
func sameProject(a, b contract.Run) bool {
	x, y := a.Profile.Forge(), b.Profile.Forge()
	if x == nil || y == nil {
		return false
	}
	if x.GitHub != nil || y.GitHub != nil {
		return x.GitHub != nil && y.GitHub != nil && strings.EqualFold(x.GitHub.Repository, y.GitHub.Repository)
	}
	return strings.TrimSuffix(x.BaseURL, "/") == strings.TrimSuffix(y.BaseURL, "/") && x.ProjectID == y.ProjectID
}
func conflicts(a, b contract.Run) bool {
	if a.ID == b.ID {
		return false
	}
	shared := !a.Isolated || !b.Isolated || a.Branch != "" && a.Branch == b.Branch
	if shared && a.Repo == b.Repo {
		return true
	}
	if shared && sameProject(a, b) {
		return true
	}
	for _, name := range a.Resources {
		if slices.Contains(b.Resources, name) {
			return true
		}
	}
	return false
}
func (s *Service) schedule() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil || len(s.active) >= s.MaxRuns {
		return
	}
	queue, err := s.Store.Queue(s.ctx)
	if err != nil {
		return
	}
	for i, item := range queue {
		r := item.Run
		if _, ok := s.active[r.ID]; ok {
			continue
		}
		if len(s.active) >= s.MaxRuns {
			return
		}
		if r.Scheduled {
			if s.Intake == nil || s.paused() {
				continue
			}
			count := 0
			for _, a := range s.active {
				if a.run.Scheduled {
					count++
				}
			}
			if count >= s.Intake.MaxActive {
				continue
			}
		}
		if r.BatchID != "" {
			count := 0
			for _, a := range s.active {
				if a.run.BatchID == r.BatchID {
					count++
				}
			}
			if count >= item.Parallelism {
				continue
			}
		}
		if r.FeedbackOperation != "" || r.NextPoll > time.Now().UnixMilli() || item.Paused {
			continue
		}
		conflict := false
		for _, a := range s.active {
			if conflicts(a.run, r) {
				conflict = true
				break
			}
		}
		// Ordinary work yields to every reservation. For overlapping
		// persisted waits, only the earlier FIFO reservation has priority.
		reservations := queue
		if r.NextPoll > 0 {
			reservations = queue[:i]
		}
		for _, other := range reservations {
			if other.Run.NextPoll > 0 && conflicts(other.Run, r) {
				conflict = true
				break
			}
		}
		if conflict {
			continue
		}
		ctx, cancel := context.WithCancel(s.ctx)
		state := active{cancel: cancel, done: make(chan struct{}), run: r}
		s.active[r.ID] = state
		go func() {
			defer close(state.done)
			defer cancel()
			s.Engine.Execute(ctx, r.ID)
			s.mu.Lock()
			delete(s.active, r.ID)
			s.mu.Unlock()
		}()
	}
}
func (s *Service) Shutdown() {
	s.cancel()
	s.mu.Lock()
	actors := []active{}
	for _, a := range s.active {
		a.cancel()
		actors = append(actors, a)
	}
	s.mu.Unlock()
	for _, a := range actors {
		<-a.done
	}
}
