package publication

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	"reviewloop/internal/contract"
)

type pipelineJob struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Pipeline struct {
		ID int `json:"id"`
	} `json:"pipeline"`
}

func (c *Client) requiredJobs(ctx context.Context, g *contract.GitLab, pipeline Pipeline) (map[string]string, bool, error) {
	type reference struct{ ID, ProjectID int }
	queue := []reference{{pipeline.ID, g.ProjectID}}
	seen := map[reference]bool{}
	jobs := []pipelineJob{}
	all := pipeline.Status == "success"
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if seen[current] {
			continue
		}
		seen[current] = true
		if len(seen) > 100 {
			return nil, false, fmt.Errorf("более 100 связанных CI pipelines")
		}
		project := *g
		project.ProjectID = current.ProjectID
		for page := 1; ; page++ {
			var part []pipelineJob
			if err := c.request(ctx, &project, "GET", fmt.Sprintf("%s/pipelines/%d/jobs?include_retried=false&per_page=100&page=%d", projectPath(&project), current.ID, page), nil, &part); err != nil {
				return nil, false, err
			}
			for _, job := range part {
				if job.Pipeline.ID != current.ID {
					return nil, false, fmt.Errorf("CI job принадлежит другому pipeline")
				}
				jobs = append(jobs, job)
			}
			if len(part) < 100 {
				break
			}
			if page >= 100 {
				return nil, false, fmt.Errorf("слишком много CI jobs")
			}
		}
		if len(seen) == 1 {
			states, complete := jobStates(g.RequiredJobs, jobs, all)
			if complete || !all {
				return states, complete, nil
			}
		}
		for page := 1; ; page++ {
			var bridges []struct {
				Downstream *struct {
					ID        int    `json:"id"`
					ProjectID int    `json:"project_id"`
					Status    string `json:"status"`
				} `json:"downstream_pipeline"`
			}
			if err := c.request(ctx, &project, "GET", fmt.Sprintf("%s/pipelines/%d/bridges?per_page=100&page=%d", projectPath(&project), current.ID, page), nil, &bridges); err != nil {
				return nil, false, err
			}
			for _, bridge := range bridges {
				if bridge.Downstream == nil {
					continue
				}
				if bridge.Downstream.ID < 1 || bridge.Downstream.ProjectID < 1 {
					return nil, false, fmt.Errorf("неверная identity downstream pipeline")
				}
				queue = append(queue, reference{bridge.Downstream.ID, bridge.Downstream.ProjectID})
			}
			if len(bridges) < 100 {
				break
			}
			if page >= 100 {
				return nil, false, fmt.Errorf("слишком много CI bridges")
			}
		}
	}
	states, complete := jobStates(g.RequiredJobs, jobs, all)
	return states, complete, nil
}
func jobStates(names []string, jobs []pipelineJob, all bool) (map[string]string, bool) {
	states := map[string]string{}
	for _, name := range names {
		count := 0
		for _, job := range jobs {
			if job.Name == name {
				count++
				states[name] = job.Status
				all = all && job.Status == "success"
			}
		}
		if count != 1 {
			states[name] = "missing_or_ambiguous"
			all = false
		}
	}
	return states, all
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
		return fmt.Errorf("already_fixed: текущий target отличается от проверенного candidate")
	}
	var pipelines []Pipeline
	query := "/pipelines?sha=" + url.QueryEscape(target) + "&ref=" + url.QueryEscape(g.TargetBranch) + "&per_page=100"
	if err = c.request(ctx, g, "GET", projectPath(g)+query, nil, &pipelines); err != nil {
		return err
	}
	for _, pipeline := range pipelines {
		if pipeline.SHA != target || pipeline.Ref != g.TargetBranch {
			continue
		}
		if err = c.request(ctx, g, "GET", projectPath(g)+"/pipelines/"+strconv.Itoa(pipeline.ID), nil, &pipeline); err != nil {
			return err
		}
		if pipeline.SHA != target || pipeline.Ref != g.TargetBranch {
			return fmt.Errorf("target pipeline identity изменилась")
		}
		jobs, ok, err := c.requiredJobs(ctx, g, pipeline)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("already_fixed: target CI и обязательные jobs ещё не подтверждены")
		}
		p := &contract.Publication{OperationID: contract.ID(), CandidateSHA: target, TargetSHA: target, PipelineID: pipeline.ID, PipelineSHA: pipeline.SHA, Status: "success", Jobs: jobs, Ready: true, ObservedAt: contract.Now()}
		return c.save(ctx, r.ID, p)
	}
	return fmt.Errorf("already_fixed: отсутствует pipeline точного target SHA")
}
