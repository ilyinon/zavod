package control

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"reviewloop/internal/contract"
	"reviewloop/internal/source"
)

// Select matching owners and their transitive dependencies. No match is
// ambiguous: ask the operator instead of silently skipping a repository.
func components(input []contract.Component, text string) ([]contract.Component, error) {
	return selectComponents(input, text, false)
}

func selectComponents(input []contract.Component, text string, all bool) ([]contract.Component, error) {
	if len(input) == 0 || len(input) > 32 {
		return nil, fmt.Errorf("workspace requires 1..32 components")
	}
	byName := map[string]contract.Component{}
	selected := map[string]bool{}
	valid := regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)
	text = strings.ToLower(text)
	for _, c := range input {
		if !valid.MatchString(c.Name) || byName[c.Name].Name != "" || strings.TrimSpace(c.Responsibility) == "" || c.Base == "" || !filepath.IsAbs(c.Repo) || !filepath.IsAbs(c.Profile) {
			return nil, fmt.Errorf("invalid component %q, expected unique name, absolute repo/profile, base and responsibility", c.Name)
		}
		byName[c.Name] = c
		selected[c.Name] = all || len(c.Match) == 0
		for _, word := range c.Match {
			word = strings.ToLower(strings.TrimSpace(word))
			if word == "" {
				return nil, fmt.Errorf("empty component selector")
			}
			if strings.Contains(text, word) {
				selected[c.Name] = true
			}
		}
	}
	var order []contract.Component
	visited := map[string]int{}
	var visit func(string) error
	visit = func(name string) error {
		c, ok := byName[name]
		if !ok || visited[name] == 1 {
			return fmt.Errorf("unknown or cyclic dependency %q", name)
		}
		if visited[name] == 2 {
			return nil
		}
		visited[name] = 1
		for _, d := range c.Depends {
			if err := visit(d); err != nil {
				return err
			}
		}
		visited[name] = 2
		order = append(order, c)
		return nil
	}
	for _, c := range input {
		if selected[c.Name] {
			if err := visit(c.Name); err != nil {
				return nil, err
			}
		}
	}
	if len(order) == 0 {
		return nil, fmt.Errorf("no component matched task")
	}
	result := order
	for _, c := range input {
		if err := visit(c.Name); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (s *Service) CreateWorkspace(ctx context.Context, in contract.WorkspaceRequest) (contract.Receipt, error) {
	digest := contract.Digest(in)
	if old, err := s.Store.Receipt(ctx, in.OperationID, digest); err != nil {
		return contract.Receipt{}, err
	} else if old != nil {
		return *old, nil
	}
	var selectedModel *contract.SavedModel
	if in.SavedModelID != "" {
		m, err := s.Store.Model(ctx, in.SavedModelID)
		if err != nil {
			return contract.Receipt{}, err
		}
		selectedModel = &m
	}
	if in.Parallelism < 1 || in.Parallelism > 32 || strings.TrimSpace(in.Key) == "" || (in.Task == "") != (in.Sources != nil) {
		return contract.Receipt{}, contract.Fail("invalid_input", "workspace requires key, parallelism and exactly one of task_text or sources")
	}
	if err := validateWorkspaceChecks(in); err != nil {
		return contract.Receipt{}, err
	}
	var docs []contract.Document
	search := in.Task
	if in.Sources != nil {
		if err := in.Sources.Validate(); err != nil {
			return contract.Receipt{}, err
		}
		var err error
		docs, err = source.Load(ctx, *in.Sources, in.Key)
		if err != nil {
			return contract.Receipt{}, err
		}
		if len(docs) == 0 {
			return contract.Receipt{}, fmt.Errorf("empty issue")
		}
		in.Task = docs[0].Body
		for _, d := range docs {
			search += "\n" + d.Body
		}
	}
	selected, err := components(in.Components, search)
	if err != nil {
		return contract.Receipt{}, contract.Fail("invalid_input", err.Error())
	}
	var plan strings.Builder
	for i, c := range selected {
		fmt.Fprintf(&plan, "%d. %s — %s", i+1, c.Name, c.Responsibility)
		if len(c.Depends) > 0 {
			fmt.Fprintf(&plan, " (после %s)", strings.Join(c.Depends, ", "))
		}
		plan.WriteByte('\n')
	}
	b := contract.Batch{ID: contract.ID(), Title: in.Key, Revision: 1, Parallelism: in.Parallelism, CreatedAt: contract.Now(), Workspace: &contract.WorkspaceRun{Key: in.Key, Plan: plan.String(), Checks: in.Checks, Status: "building"}}
	var runs []contract.Run
	var arts []contract.Artifact
	defer func() {
		for _, r := range runs {
			s.Store.DiscardUncommitted(r.ID)
		}
	}()
	for i, c := range selected {
		p, err := componentProfile(c, in, selectedModel)
		if err != nil {
			return contract.Receipt{}, err
		}
		r, files, err := s.Prepare(ctx, contract.CreateRun{Key: in.Key, Task: in.Task, Repo: c.Repo, Base: c.Base, Documents: docs, Profile: p, Publish: in.Publish})
		if err != nil {
			return contract.Receipt{}, fmt.Errorf("%s: %w", c.Name, err)
		}
		r.BatchID = b.ID
		r.Member = &contract.Member{Name: c.Name, Depends: c.Depends, Lead: i == 0, Plan: plan.String()}
		if len(c.Depends) > 0 {
			r.Status = "workspace_blocked"
		}
		runs = append(runs, r)
		for _, other := range runs[:i] {
			if other.Repo == r.Repo || sameProject(other, r) {
				return contract.Receipt{}, fmt.Errorf("duplicate workspace repo or GitLab project %s", c.Name)
			}
		}
		b.RunIDs = append(b.RunIDs, r.ID)
		arts = append(arts, files...)
	}
	return s.Store.CreateBatch(ctx, b, runs, arts, in.OperationID, digest)
}

func validateWorkspaceChecks(in contract.WorkspaceRequest) error {
	if in.Checks.ReviewByModel == (len(in.Checks.Review) > 0) {
		return contract.Fail("invalid_input", "choose exactly one of review or review_by_model")
	}
	commands := [][]string{in.Checks.Contracts, in.Checks.Integration}
	if !in.Checks.ReviewByModel {
		commands = append(commands, in.Checks.Review)
	}
	for _, cmd := range commands {
		if len(cmd) == 0 || strings.TrimSpace(cmd[0]) == "" {
			return contract.Fail("invalid_input", "review, contracts and integration commands are required")
		}
	}
	return nil
}

func componentProfile(c contract.Component, in contract.WorkspaceRequest, selectedModel *contract.SavedModel) (contract.Profile, error) {
	data, err := os.ReadFile(c.Profile)
	if err != nil {
		return contract.Profile{}, err
	}
	var p contract.Profile
	if err = contract.Decode(data, &p); err != nil {
		return contract.Profile{}, err
	}
	if selectedModel != nil {
		if err = selectedModel.Bind(&p); err != nil {
			return contract.Profile{}, err
		}
	}
	if p.Sources != nil && contract.Digest(p.Sources) != contract.Digest(in.Sources) {
		return contract.Profile{}, fmt.Errorf("%s: configure shared sources in workspace", c.Name)
	}
	p.Sources = in.Sources
	if p.RefreshSources || p.GitHub != nil || in.Publish && (p.GitLab == nil || p.GitLab.SkipCI) {
		return contract.Profile{}, fmt.Errorf("%s: workspace needs frozen requirements and GitLab CI for publication", c.Name)
	}
	for n, f := range p.ContextFiles {
		if !filepath.IsAbs(f) {
			p.ContextFiles[n] = filepath.Join(filepath.Dir(c.Profile), f)
		}
	}
	return p, nil
}
