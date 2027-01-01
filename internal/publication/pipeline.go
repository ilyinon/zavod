package publication

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"reviewloop/internal/contract"
)

func newestFirst(a, b Pipeline) int { return cmp.Compare(b.ID, a.ID) }

type pipelineJob struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Reason   string `json:"failure_reason"`
	Optional bool   `json:"allow_failure"`
	Retried  bool   `json:"retried"`
	Pipeline struct {
		ID int `json:"id"`
	} `json:"pipeline"`
}

type bridge struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Downstream *struct {
		ID        int `json:"id"`
		ProjectID int `json:"project_id"`
	} `json:"downstream_pipeline"`
}

func pages[T any](ctx context.Context, c *Client, g *contract.GitLab, path string) ([]T, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	var all []T
	for page := 1; page <= 100; page++ {
		var part []T
		if err := c.request(ctx, g, "GET", fmt.Sprintf("%s%sper_page=100&page=%d", path, sep, page), nil, &part); err != nil {
			return nil, err
		}
		if part == nil || len(part) > 100 {
			return nil, fmt.Errorf("invalid GitLab page")
		}
		all = append(all, part...)
		if len(part) < 100 {
			return all, nil
		}
	}
	return nil, fmt.Errorf("GitLab page limit exceeded")
}

func (c *Client) graph(ctx context.Context, g *contract.GitLab, pipeline Pipeline) ([]contract.JobEvidence, error) {
	type ref struct{ project, id int }
	type node struct {
		ref
		path []string
	}
	root := ref{g.ProjectID, pipeline.ID}
	queue := []node{{root, nil}}
	seen := map[ref][]string{root: nil}
	var jobs []contract.JobEvidence
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		project := *g
		project.ProjectID = cur.project
		prefix := fmt.Sprintf("%s/pipelines/%d", projectPath(&project), cur.id)
		list, err := pages[pipelineJob](ctx, c, &project, prefix+"/jobs?include_retried=false")
		if err != nil {
			return nil, err
		}
		for _, j := range list {
			if j.ID < 1 || j.Pipeline.ID != cur.id || j.Name == "" {
				return nil, fmt.Errorf("CI job identity mismatch")
			}
			if !j.Retried {
				jobs = append(jobs, contract.JobEvidence{ProjectID: cur.project, PipelineID: cur.id, BridgePath: cur.path, JobID: j.ID, Name: j.Name, Status: j.Status, Reason: j.Reason, Optional: j.Optional})
			}
		}
		links, err := pages[bridge](ctx, c, &project, prefix+"/bridges")
		if err != nil {
			return nil, err
		}
		for _, b := range links {
			d := b.Downstream
			if d == nil {
				switch b.Status {
				case "skipped", "manual", "failed", "canceled":
					continue
				}
				return nil, contract.Fail("ci_graph_pending", "Downstream pipeline not yet available")
			}
			if d.ID < 1 || d.ProjectID < 1 {
				return nil, fmt.Errorf("invalid downstream identity")
			}
			key := ref{d.ProjectID, d.ID}
			path := append(slices.Clone(cur.path), b.Name)
			if prev, ok := seen[key]; ok {
				if !slices.Equal(prev, path) {
					return nil, contract.Fail("ci_ambiguous", "multiple paths to downstream pipeline")
				}
				continue
			}
			if len(seen) >= 100 {
				return nil, fmt.Errorf("CI pipeline limit exceeded")
			}
			seen[key] = path
			queue = append(queue, node{key, path})
		}
	}
	return jobs, nil
}

type verdict struct {
	states   map[string]string
	evidence map[string]contract.JobEvidence
	failed   []contract.JobEvidence
	outcome  string
}

func selectJobs(g *contract.GitLab, p Pipeline, jobs []contract.JobEvidence) verdict {
	v := verdict{states: map[string]string{}, evidence: map[string]contract.JobEvidence{}, outcome: "passed"}
	if p.Status != "success" {
		v.outcome = "pending"
	}
	for _, key := range g.RequiredJobs {
		scope, scoped := g.JobScopes[key]
		name := key
		if scope.Name != "" {
			name = scope.Name
		}
		for _, j := range jobs {
			if j.Name != name || scoped && (j.ProjectID != scope.ProjectID || !slices.Equal(scope.BridgePath, j.BridgePath)) {
				continue
			}
			if _, ok := v.states[key]; ok {
				v.states[key] = "ambiguous"
				delete(v.evidence, key)
				v.outcome = "ambiguous"
				break
			}
			v.states[key] = j.Status
			v.evidence[key] = j
		}
		if v.states[key] == "" {
			v.states[key] = "missing"
		}
		if v.states[key] != "success" && v.outcome == "passed" {
			v.outcome = "pending"
		}
	}
	if p.Status == "canceled" {
		v.outcome = "cancelled"
		return v
	}
	if v.outcome == "ambiguous" {
		return v
	}
	for _, j := range jobs {
		required := false
		for _, selected := range v.evidence {
			if j.ProjectID == selected.ProjectID && j.JobID == selected.JobID {
				required = true
				break
			}
		}
		if required && j.Status == "canceled" {
			v.outcome = "cancelled"
			return v
		}
		if j.Status == "failed" && (required || p.Status == "failed" && j.ProjectID == g.ProjectID && j.PipelineID == p.ID && !j.Optional) {
			v.failed = append(v.failed, j)
		}
	}
	if len(v.failed) > 0 {
		v.outcome = "code_failure"
		for _, j := range v.failed {
			switch j.Reason {
			case "", "script_failure":
			case "runner_system_failure", "stuck_or_timeout_failure", "scheduler_failure", "api_failure", "runner_unsupported", "job_execution_timeout", "missing_dependency_failure", "data_integrity_failure":
				v.outcome = "infra_failure"
				if j.Reason == "scheduler_failure" || j.Reason == "runner_system_failure" || j.Reason == "runner_unsupported" {
					v.outcome = "runner_unavailable"
				}
				if j.Reason == "missing_dependency_failure" {
					v.outcome = "configuration_error"
				}
				return v
			default:
				v.outcome = "unknown"
				return v
			}
		}
	} else if p.Status == "failed" || p.Status == "skipped" {
		v.outcome = "unknown"
	}
	return v
}

func (c *Client) VerifyTarget(ctx context.Context, r contract.Run) error {
	g := r.Profile.GitLab
	if err := r.Profile.Validate(true); err != nil {
		return err
	}
	target, err := c.branch(ctx, g, g.TargetBranch)
	if err != nil {
		return err
	}
	if target != r.CandidateSHA {
		return contract.Fail("evidence_stale", "already_fixed: текущий target отличается от проверенного candidate")
	}

	query := "/pipelines?sha=" + url.QueryEscape(target) + "&ref=" + url.QueryEscape(g.TargetBranch)
	pipelines, err := pages[Pipeline](ctx, c, g, projectPath(g)+query)
	if err != nil {
		return err
	}
	slices.SortFunc(pipelines, newestFirst)
	for _, pipeline := range pipelines {
		if pipeline.SHA != target || pipeline.Ref != g.TargetBranch {
			continue
		}
		id := pipeline.ID
		pipeline = Pipeline{}
		if err = c.request(ctx, g, "GET", projectPath(g)+"/pipelines/"+strconv.Itoa(id), nil, &pipeline); err != nil {
			return err
		}
		if pipeline.ID != id || pipeline.SHA != target || pipeline.Ref != g.TargetBranch {
			return fmt.Errorf("target pipeline identity изменилась")
		}
		jobs, err := c.graph(ctx, g, pipeline)
		if err != nil {
			return err
		}
		v := selectJobs(g, pipeline, jobs)
		if v.outcome != "passed" {
			return fmt.Errorf("already_fixed: target CI и обязательные jobs ещё не подтверждены")
		}
		if err = c.checkTarget(ctx, g, target); err != nil {
			return err
		}
		p := &contract.Publication{OperationID: contract.ID(), CandidateSHA: target, TargetSHA: target, PipelineID: pipeline.ID, PipelineSHA: pipeline.SHA, Status: "success", Jobs: v.states, Evidence: v.evidence, Outcome: v.outcome, Ready: true, ObservedAt: contract.Now()}
		return c.save(ctx, r.ID, p)
	}
	return fmt.Errorf("already_fixed: отсутствует pipeline точного target SHA")
}
