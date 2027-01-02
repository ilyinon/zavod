package run

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

var failedTest = regexp.MustCompile(`(?m)--- FAIL: (Test[A-Za-z0-9_]+)`)

// Derive observations from controller evidence. Do not persist prompts, raw
// logs or a model's unverified diagnosis as facts about a later task.
func (e *Engine) complete(ctx context.Context, r contract.Run, finish func(*contract.Run) error) error {
	var facts []store.Fact
	var artifacts []contract.Artifact
	if r.Profile.Forge() != nil && r.AuthorArtifact != "" && r.CandidateSHA != r.BaseSHA {
		draft, err := e.mrDraft(ctx, r)
		if err != nil {
			return err
		}
		artifacts = append(artifacts, draft)
	}
	var stats *contract.DiffStats
	var paths string
	if r.Repo != "" && len(r.Gates["checks"].Artifacts) > 0 {
		raw, err := workspace.Git(ctx, filepath.Join(e.Store.RunDir(r.ID), "work"), "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", r.BaseSHA, r.CandidateSHA, "--")
		if err == nil {
			stats, paths, err = parseNumstat(raw, r.CandidateSHA)
		}
		if err != nil && !r.Profile.DisableMemory {
			return err
		}
	}
	if !r.Profile.DisableMemory && stats != nil {
		ids := r.Gates["checks"].Artifacts
		for _, v := range r.Ledger {
			if v.Stage == "code_review" && v.Status == "verified_fixed" && v.LastTarget == r.CandidateSHA && v.Evidence != "" {
				facts = append(facts, store.Fact{Kind: "review_pattern", Text: "Verified correction at " + v.Finding.Location + " (" + v.Finding.Reviewer + ") in " + paths, Evidence: []string{v.Evidence}})
			}
		}
		if r.RegressionProof != "" {
			facts = append(facts, store.Fact{Kind: "test_strategy", Text: "Go regression on base and candidate for " + paths, Evidence: ids})
		}
		passed := map[string]string{}
		for _, id := range ids {
			a, raw, err := e.Store.Artifact(ctx, id)
			if err != nil {
				return err
			}
			if a.Kind == "regression_recheck" {
				var record struct {
					Source string `json:"source"`
					Result struct {
						State string `json:"state"`
					} `json:"result"`
				}
				if json.Unmarshal(raw, &record) == nil && record.Result.State == "passed" {
					facts = append(facts, store.Fact{Kind: "failure", Text: "Регрессионная проверка Go сначала воспроизвела дефект, затем прошла. Область изменений " + paths, Evidence: []string{record.Source, id}})
				}
			}
			passed[a.Kind] = id
		}
		var names []string
		for _, command := range r.Profile.Checks.Required {
			if passed["check:"+command.ID] != "" {
				names = append(names, command.ID)
			}
		}
		if len(names) > 0 {
			facts = append(facts, store.Fact{Kind: "project", Text: process.Redact("Обязательные проверки "+strings.Join(names, ", ")+" пройдены. Область изменений "+paths, e.secrets(r)), Evidence: ids})
		}
		arts, err := e.Store.Artifacts(ctx, r.ID)
		if err != nil {
			return err
		}
		for _, a := range arts {
			if a.Kind == "ci_failure" && r.Publication != nil && r.Publication.Ready && len(facts) < 8 {
				_, data, err := e.Store.Artifact(ctx, a.ID)
				if err != nil {
					continue
				}
				summary, _, _ := strings.Cut(string(data), "\n")
				if len(summary) > 100 {
					continue
				}
				facts = append(facts, store.Fact{Kind: "failure", Text: fmt.Sprintf("%s. Затем обязательные jobs прошли в pipeline %d. Затронуты %s", summary, r.Publication.PipelineID, paths), Evidence: []string{a.ID}})
				continue
			}
			green := passed[a.Kind]
			if green == "" || a.ID == green || len(facts) >= 8 {
				continue
			}
			_, data, err := e.Store.Artifact(ctx, a.ID)
			if err != nil {
				continue
			}
			var record struct {
				SHA    string         `json:"candidate_sha"`
				Result process.Result `json:"result"`
			}
			if json.Unmarshal(data, &record) != nil || record.Result.Category != "exit_error" || record.SHA == "" {
				continue
			}
			test := ""
			if m := failedTest.FindStringSubmatch(record.Result.Output); len(m) > 1 {
				test = " (" + m[1] + ")"
			}
			facts = append(facts, store.Fact{Kind: "failure", Text: fmt.Sprintf("Проверка %s%s завершилась ошибкой на %s, затем команда прошла на %s. Затронуты %s", a.Kind, test, record.SHA, r.CandidateSHA, paths), Evidence: []string{a.ID, green}})
		}
	}
	for i := range facts {
		facts[i].Text = process.Redact(facts[i].Text, e.secrets(r))
	}
	if r.Publish {
		if err := e.Publication.ConfirmDelivery(ctx, r); err != nil {
			return e.handleChangedRequirements(ctx, r, err)
		}
	} else if err := e.readiness(ctx, r); err != nil {
		return e.handleChangedRequirements(ctx, r, err)
	}
	return e.Store.Complete(ctx, r.ID, func(cur *contract.Run) error {
		if cur.Revision != r.Revision || cur.Phase != r.Phase || cur.InputVersion != r.InputVersion || cur.CandidateSHA != r.CandidateSHA || cur.Status != "running" {
			return context.Canceled
		}
		cur.DiffStats = stats
		cur.VerifiedAt = contract.Now()
		return finish(cur)
	}, facts, artifacts...)
}
