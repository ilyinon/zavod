package publication

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
	"reviewloop/internal/workspace"
)

type workflow struct {
	ID       int
	Workflow int    `json:"workflow_id"`
	SHA      string `json:"head_sha"`
	Branch   string `json:"head_branch"`
	Repo     struct {
		FullName string `json:"full_name"`
	} `json:"head_repository"`
	Event, Status, Conclusion string
	PullRequests              []struct {
		Number     int
		Head, Base ghRef
	} `json:"pull_requests"`
}
type actionJob struct {
	ID                       int
	Run                      int    `json:"run_id"`
	SHA                      string `json:"head_sha"`
	Name, Status, Conclusion string
	Steps                    []struct{ Name, Conclusion string }
}

func actionStatus(status, result string) string {
	if status != "completed" {
		return "pending"
	}
	switch result {
	case "success", "skipped":
		return result
	case "cancelled":
		return "canceled"
	case "failure", "timed_out":
		return "failed"
	default:
		return "unknown"
	}
}

// A commit can back multiple PRs against different targets. A PR
// workflow is eligible only with an explicit matching comparison.
func (w workflow) matches(r contract.Run, p *contract.Publication, g *contract.GitLab) bool {
	if w.Branch != r.Branch || w.SHA != r.CandidateSHA || !strings.EqualFold(w.Repo.FullName, g.GitHub.Repository) {
		return false
	}
	if w.Event == "push" {
		return true
	}
	if w.Event != "pull_request" || p.MRIID < 1 || p.TargetSHA == "" {
		return false
	}
	for _, pr := range w.PullRequests {
		if pr.Number == p.MRIID && pr.Head.SHA == r.CandidateSHA && pr.Head.Ref == r.Branch && pr.Base.Ref == g.TargetBranch && pr.Base.SHA == p.TargetSHA {
			return true
		}
	}
	return false
}

// Reject partial or shifting pages, including repeated rows across pages.
type actionPages struct {
	total int
	seen  map[int]bool
}

func (a *actionPages) accept(page, total, count int) bool {
	if page == 1 {
		a.total = total
		a.seen = map[int]bool{}
	}
	return total == a.total && total >= len(a.seen) && count == min(100, total-len(a.seen))
}
func (a *actionPages) add(id int) bool {
	if id <= 0 || a.seen[id] {
		return false
	}
	a.seen[id] = true
	return true
}

// Bind required jobs to the newest runs for this head and repository. An
// ambiguous job name across workflows must never turn into a green check.
func (c *Client) actions(ctx context.Context, r contract.Run, p *contract.Publication) error {
	g := r.Profile.Forge()
	h := github{c}
	p.PipelineID = 0
	p.PipelineSHA = r.CandidateSHA
	p.ObservedAt = contract.Now()
	p.Status, p.Outcome, p.Jobs, p.Evidence = "waiting", "pending", nil, nil
	var runs actionPages
	latest := map[string]workflow{}
	for page := 1; ; page++ {
		if page > 10 {
			return contract.Fail("ci_ambiguous", "GitHub Actions list exceeds API limit")
		}
		var list struct {
			Total *int       `json:"total_count"`
			Runs  []workflow `json:"workflow_runs"`
		}
		path := fmt.Sprintf("%s/actions/runs?head_sha=%s&per_page=100&page=%d", repoPath(g), url.QueryEscape(r.CandidateSHA), page)
		if err := h.call(ctx, g, path, nil, &list); err != nil {
			return err
		}
		if list.Total == nil || list.Runs == nil {
			return nil
		}
		if *list.Total > 1000 {
			return contract.Fail("ci_ambiguous", "too many workflow runs")
		}
		if !runs.accept(page, *list.Total, len(list.Runs)) {
			return nil
		}
		for _, v := range list.Runs {
			if !runs.add(v.ID) {
				return nil
			}
			if !v.matches(r, p, g) {
				continue
			}
			if v.Workflow < 1 {
				return fmt.Errorf("invalid workflow id")
			}
			key := fmt.Sprintf("%d/%s", v.Workflow, v.Event)
			if latest[key].ID < v.ID {
				latest[key] = v
			}
		}
		if page*100 >= *list.Total {
			break
		}
	}
	var jobs []contract.JobEvidence
	failed, waiting := false, false
	var workflowBlock string
	var pipelineID int
	for _, v := range latest {
		// An unfinished workflow can still add a required job with the same name.
		if !slices.ContainsFunc(g.RequiredJobs, func(name string) bool {
			id := g.GitHub.WorkflowIDs[name]
			return id == 0 || id == v.Workflow
		}) {
			continue
		}
		waiting = waiting || v.Status != "completed"
		var pages actionPages
		for page := 1; ; page++ {
			if page > 10 {
				return contract.Fail("ci_ambiguous", "too many Actions jobs")
			}
			var data struct {
				Total *int `json:"total_count"`
				Jobs  []actionJob
			}
			path := fmt.Sprintf("%s/actions/runs/%d/jobs?filter=latest&per_page=100&page=%d", repoPath(g), v.ID, page)
			if err := h.call(ctx, g, path, nil, &data); err != nil {
				return err
			}
			if data.Total == nil || data.Jobs == nil {
				return nil
			}
			if *data.Total > 1000 {
				return contract.Fail("ci_ambiguous", "too many Actions jobs")
			}
			if !pages.accept(page, *data.Total, len(data.Jobs)) {
				return nil
			}
			for _, j := range data.Jobs {
				if !pages.add(j.ID) {
					return nil
				}
				if id := g.GitHub.WorkflowIDs[j.Name]; id != 0 && id != v.Workflow {
					continue
				}
				if !slices.Contains(g.RequiredJobs, j.Name) {
					continue
				}
				if j.Run != v.ID || j.SHA != r.CandidateSHA {
					return contract.Fail("evidence_stale", "Actions job does not match candidate")
				}
				state := actionStatus(j.Status, j.Conclusion)
				if state == "success" && actionStatus(v.Status, v.Conclusion) != "success" {
					// Keep successful job evidence when an unrelated job
					// blocked the workflow. Only failed required jobs trigger repair.
					switch actionStatus(v.Status, v.Conclusion) {
					case "pending":
						state = "pending"
					case "canceled":
						if workflowBlock == "" {
							workflowBlock = "cancelled"
						}
					default:
						workflowBlock = "workflow_failed"
					}
				}
				if state == "failed" {
					failed = true
				}
				pipelineID = max(v.ID, pipelineID)
				evidence := contract.JobEvidence{Name: j.Name, PipelineID: v.ID, JobID: j.ID, Status: state}
				if state == "failed" {
					for _, step := range j.Steps {
						if step.Conclusion == "failure" || step.Conclusion == "timed_out" {
							evidence.FailedStep = fmt.Sprintf("failed step %.300s", process.Redact(step.Name, workspace.Secrets(r.Profile)))
							break
						}
					}
				}
				jobs = append(jobs, evidence)
			}
			if page*100 >= *data.Total {
				break
			}
		}
	}
	p.PipelineID = pipelineID
	if len(latest) > 0 && !waiting {
		p.Status = "success"
	}
	if failed {
		p.Status = "failed"
	}
	v := selectJobs(g, Pipeline{Status: p.Status, ID: p.PipelineID}, jobs)
	p.Outcome, p.Jobs, p.Evidence = v.outcome, v.states, v.evidence
	if workflowBlock != "" && (v.outcome == "passed" || v.outcome == "pending") {
		p.Status, p.Outcome = "failed", workflowBlock
		if workflowBlock == "cancelled" {
			p.Status = "canceled"
		}
		return nil
	}
	if v.outcome == "pending" && slices.ContainsFunc(jobs, func(j contract.JobEvidence) bool { return j.Status == "pending" }) {
		p.Status = "waiting"
	}
	return nil
}
func (c *Client) githubFailure(ctx context.Context, r contract.Run, p *contract.Publication) error {
	var failed []string
	for name, j := range p.Evidence {
		if j.Status == "failed" {
			failed = append(failed, fmt.Sprintf("%s (workflow %d, job %d) %s", name, j.PipelineID, j.JobID, j.FailedStep))
		}
	}
	slices.Sort(failed)
	secrets := workspace.Secrets(r.Profile)
	summary := process.Redact("GitHub Actions failed: "+strings.Join(failed, ", "), secrets)
	return c.recordFailure(ctx, r, summary, secrets)
}
