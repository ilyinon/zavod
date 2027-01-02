package evals

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/control"
	"reviewloop/internal/regression"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

type Trial struct {
	Status string         `json:"status,omitempty"`
	Oracle string         `json:"oracle,omitempty"`
	Stop   *contract.Stop `json:"stop,omitempty"`
	Case
	Route        string              `json:"effective_route"`
	Predicted    bool                `json:"blocked"`
	Milliseconds int64               `json:"elapsed_ms"`
	Metrics      store.RunMetrics    `json:"metrics"`
	Findings     []contract.Finding  `json:"findings"`
	Decisions    []contract.Decision `json:"decisions"`
}
type Score struct {
	Accepted, Escaped, Inconclusive, Stopped       int
	AutonomousRate, FirstPassRate, CostPerAccepted *float64
	TP, FP, TN, FN                                 int
	Precision, Recall                              *float64
	InputTokens, OutputTokens                      int64
	EstimatedUSD                                   *float64
	Trials                                         []Trial
}

func ratio(a, b int) *float64 {
	if b == 0 {
		return nil
	}
	v := float64(a) / float64(b)
	return &v
}
func (s *Score) add(t Trial) {
	if t.Oracle != "" {
		switch t.Oracle {
		case "passed":
			s.Accepted++
		case "failed":
			s.Escaped++
		case "stopped":
			s.Stopped++
		default:
			s.Inconclusive++
		}
	} else {
		switch {
		case t.Defect && t.Predicted:
			s.TP++
		case t.Defect:
			s.FN++
		case t.Predicted:
			s.FP++
		default:
			s.TN++
		}
		s.Precision = ratio(s.TP, s.TP+s.FP)
		s.Recall = ratio(s.TP, s.TP+s.FN)
	}
	s.InputTokens += t.Metrics.Total.Input
	s.OutputTokens += t.Metrics.Total.Output
	if len(s.Trials) == 0 {
		s.EstimatedUSD = new(float64)
	}
	if t.Metrics.Total.Cost == nil {
		s.EstimatedUSD = nil
	} else if s.EstimatedUSD != nil {
		*s.EstimatedUSD += *t.Metrics.Total.Cost
	}
	s.Trials = append(s.Trials, t)
	if t.Oracle != "" {
		autonomous, first := 0, 0
		for _, trial := range s.Trials {
			if trial.Oracle != "passed" {
				continue
			}
			if trial.Metrics.AutonomousComplete {
				autonomous++
			}
			if trial.Metrics.FirstPass {
				first++
			}
		}
		s.AutonomousRate = ratio(autonomous, len(s.Trials))
		s.FirstPassRate = ratio(first, len(s.Trials))
		s.CostPerAccepted = nil
		if s.EstimatedUSD != nil && s.Accepted > 0 {
			v := *s.EstimatedUSD / float64(s.Accepted)
			s.CostPerAccepted = &v
		}
	}
}

func Run(ctx context.Context, p contract.Profile, filter string, repeat int) (Score, error) {
	return evaluate(ctx, p, filter, repeat, false)
}

func RunLoop(ctx context.Context, p contract.Profile, filter string, repeat int) (Score, error) {
	if p.RegressionImage == "" {
		return Score{}, fmt.Errorf("--loop requires regression_image pinned by digest")
	}
	p.Execution.Mode = "docker"
	p.Execution.Image = p.RegressionImage
	p.HumanValidatePlan = false
	return evaluate(ctx, p, filter, repeat, true)
}

func LoopCases() []Case {
	var result []Case
	for _, c := range Cases() {
		if c.Defect {
			result = append(result, c)
		}
	}
	return result
}

func evaluate(ctx context.Context, p contract.Profile, filter string, repeat int, loop bool) (Score, error) {
	var score Score
	cases := Cases()
	if loop {
		cases = LoopCases()
	}
	p.Adaptive = false
	p.RefreshSources = false
	if repeat < 1 || repeat > 100 {
		return score, fmt.Errorf("repeat must be 1..100")
	}
	// No configured host commands, extra inputs, publication, or prior task memory.
	p.ContextFiles = nil
	p.DisableMemory = true
	p.GitLab = nil
	p.GitHub = nil
	p.Criteria = nil
	p.Sources = nil
	p.Execution.Env = map[string]string{"GOPROXY": "off", "GOWORK": "off", "GOTOOLCHAIN": "local"}
	p.Execution.SecretEnv = nil
	p.Checks.Before = nil
	p.Checks.After = nil
	p.Checks.Setup = nil
	p.Checks.Required = []contract.Command{{ID: "compile", Argv: []string{"go", "build", "."}}}
	p.CommitPolicy.RequireKey = false
	p.CommitPolicy.SubjectPattern = ""
	p.CommitPolicy.ForbiddenPatterns = nil
	for i := 0; i < repeat; i++ {
		for _, c := range cases {
			if filter != "" && filter != c.Name {
				continue
			}
			trial, err := runCase(ctx, p, c, loop)
			if err != nil {
				return score, fmt.Errorf("%s: %w", c.Name, err)
			}
			score.add(trial)
		}
	}
	if len(score.Trials) == 0 {
		return score, fmt.Errorf("unknown case %q", filter)
	}
	return score, nil
}

func runCase(ctx context.Context, p contract.Profile, c Case, loop bool) (Trial, error) {
	t := Trial{Case: c}
	start := time.Now()
	root, err := os.MkdirTemp("", "reviewloop-eval-")
	if err != nil {
		return t, err
	}
	defer os.RemoveAll(root)
	repo := filepath.Join(root, "repo")
	if err = os.Mkdir(repo, 0700); err != nil {
		return t, err
	}
	if err = write(repo, "go.mod", module); err != nil {
		return t, err
	}
	base := "package sample\n"
	if loop {
		base = c.source()
	}
	if err = write(repo, "sample.go", base); err != nil {
		return t, err
	}
	for _, args := range [][]string{{"init", "-b", "main"}, {"add", "."}, {"-c", "user.name=ReviewLoop", "-c", "user.email=eval@localhost", "-c", "commit.gpgsign=false", "commit", "-m", "base"}} {
		if _, err = workspace.Git(ctx, repo, args...); err != nil {
			return t, err
		}
	}
	db, err := store.Open(filepath.Join(root, "state"))
	if err != nil {
		return t, err
	}
	defer db.Close()
	s := control.New(ctx, db)
	defer s.Shutdown()
	input := contract.CreateRun{Key: "REVIEW", Repo: repo, Base: "main", Task: c.pair.task, Profile: p}
	if loop {
		input.OperationID = contract.ID()
		input.Task = "Repair sample.go. Preserve the signature of " + c.pair.signature + ". " + input.Task
		receipt, err := s.Create(ctx, input)
		if err != nil {
			return t, err
		}
		s.Engine.Execute(ctx, receipt.RunID)
		if ctx.Err() != nil {
			return t, ctx.Err()
		}
		final, err := db.Get(ctx, receipt.RunID)
		if err != nil {
			return t, err
		}
		t.Status = final.Status
		t.Stop = final.Stop
		t.Route = final.Route
		t.Findings = final.Findings
		t.Decisions = final.Decisions
		t.Metrics, err = db.Metrics(ctx, final.ID)
		if err != nil {
			return t, err
		}
		t.Oracle = "stopped"
		if final.Status == "verified_local" || final.Status == "already_fixed" {
			snapshot, err := workspace.Snapshot(ctx, db.RunDir(final.ID), final, "oracle-"+contract.ID())
			if err != nil {
				return t, err
			}
			source := fmt.Sprintf("package sample\nimport \"testing\"\nfunc TestReviewLoopRegression(t *testing.T){if !(%s){t.Fatal(\"REVIEWLOOP_EXPECTED counterexample\")}}", c.pair.example)
			result, err := regression.Execute(ctx, p.RegressionImage, filepath.Join(snapshot, "head"), ".", source)
			if err != nil {
				return t, err
			}
			t.Oracle = result.State
		}
		t.Milliseconds = time.Since(start).Milliseconds()
		return t, nil
	}
	r, arts, err := s.Prepare(ctx, input)
	if err != nil {
		return t, err
	}
	dir := db.RunDir(r.ID)
	if err = workspace.Prepare(ctx, dir, r); err != nil {
		return t, err
	}
	if err = write(filepath.Join(dir, "work"), "sample.go", c.source()); err != nil {
		return t, err
	}
	r.CandidateSHA, err = workspace.Commit(ctx, dir, r, "Implement contract")
	if err != nil {
		return t, err
	}
	r.Phase = "checks"
	r.Status = "running"
	r.Plan = "Реализовать контракт из задачи в sample.go."
	r.PlanVersion = contract.Digest(r.Plan)
	if _, err = db.Create(ctx, r, contract.ID(), "eval", arts); err != nil {
		return t, err
	}
	if err = s.Engine.EvaluateCandidate(ctx, r); err != nil {
		return t, err
	}
	final, err := db.Get(ctx, r.ID)
	if err != nil {
		return t, err
	}
	t.Route = final.Route
	t.Findings = final.Findings
	t.Decisions = final.Decisions
	t.Predicted = final.Phase != "publish"
	t.Metrics, err = db.Metrics(ctx, r.ID)
	t.Milliseconds = time.Since(start).Milliseconds()
	return t, err
}
