package publication

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
	"reviewloop/internal/store"
	"reviewloop/internal/workspace"
)

type Client struct {
	Store *store.Store
	HTTP  *http.Client
}

func New(s *store.Store) *Client {
	return &Client{Store: s, HTTP: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}
func (c *Client) request(ctx context.Context, g *contract.GitLab, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(g.BaseURL, "/")+"/api/v4"+path, reader)
	if err != nil {
		return err
	}
	secret := os.Getenv(g.AuthEnv)
	if secret == "" {
		return fmt.Errorf("auth: отсутствует %s", g.AuthEnv)
	}
	req.Header.Set("PRIVATE-TOKEN", secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20+1))
	if err != nil {
		return err
	}
	if len(data) > 4<<20 {
		return fmt.Errorf("слишком большой ответ GitLab")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("GitLab HTTP %d", resp.StatusCode)
	}
	if out != nil {
		if raw, ok := out.(*[]byte); ok {
			*raw = data
			return nil
		}
		return json.Unmarshal(data, out)
	}
	return nil
}
func projectPath(g *contract.GitLab) string { return "/projects/" + strconv.Itoa(g.ProjectID) }

type MR struct {
	IID         int    `json:"iid"`
	ProjectID   int    `json:"project_id"`
	Source      string `json:"source_branch"`
	Target      string `json:"target_branch"`
	State       string `json:"state"`
	SHA         string `json:"sha"`
	URL         string `json:"web_url"`
	Title       string `json:"title"`
	Draft       bool   `json:"draft"`
	MergeStatus string `json:"detailed_merge_status"`
	Author      struct {
		ID int `json:"id"`
	} `json:"author"`
}
type Pipeline struct {
	ID     int    `json:"id"`
	SHA    string `json:"sha"`
	Ref    string `json:"ref"`
	Status string `json:"status"`
	Source string `json:"source"`
}

func (c *Client) branch(ctx context.Context, g *contract.GitLab, name string) (string, error) {
	var result struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	err := c.request(ctx, g, "GET", projectPath(g)+"/repository/branches/"+url.PathEscape(name), nil, &result)
	return result.Commit.ID, err
}
func sameOrigin(a, b string) bool {
	x, e := url.Parse(a)
	y, f := url.Parse(b)
	return e == nil && f == nil && x.Scheme == y.Scheme && x.Host == y.Host && x.User == nil
}
func (c *Client) Publish(ctx context.Context, r contract.Run) error {
	g := r.Profile.GitLab
	if err := r.Profile.Validate(true); err != nil {
		return err
	}
	if err := workspace.Clean(ctx, filepath.Join(c.Store.RunDir(r.ID), "work"), r.CandidateSHA, r.Branch); err != nil {
		return err
	}
	var user struct {
		ID int `json:"id"`
	}
	if err := c.request(ctx, g, "GET", "/user", nil, &user); err != nil {
		return err
	}
	var project struct {
		ID      int    `json:"id"`
		RepoURL string `json:"http_url_to_repo"`
	}
	if err := c.request(ctx, g, "GET", projectPath(g), nil, &project); err != nil {
		return err
	}
	if project.ID != g.ProjectID || !sameOrigin(project.RepoURL, g.BaseURL) {
		return fmt.Errorf("проект или origin GitLab не совпадает")
	}
	p := r.Publication
	newPublication := p == nil
	if p == nil {
		p = &contract.Publication{OperationID: contract.ID(), UserID: user.ID, Jobs: map[string]string{}}
	}
	if p.UserID != user.ID {
		return fmt.Errorf("изменился владелец публикации")
	}
	target, err := c.branch(ctx, g, g.TargetBranch)
	if err != nil {
		return err
	}
	if p.TargetSHA != "" && target != p.TargetSHA && g.TargetPolicy == "require_same_target" {
		return fmt.Errorf("target изменился")
	}
	p.TargetSHA = target
	var existing []MR
	query := "?scope=all&state=opened&source_branch=" + url.QueryEscape(r.Branch) + "&target_branch=" + url.QueryEscape(g.TargetBranch)
	if err = c.request(ctx, g, "GET", projectPath(g)+"/merge_requests"+query, nil, &existing); err != nil {
		return err
	}
	if len(existing) > 1 {
		return fmt.Errorf("outcome_unknown: несколько MR для ветки")
	}
	if newPublication && len(existing) > 0 {
		return fmt.Errorf("ветка уже связана с MR другого запуска")
	}
	for _, mr := range existing {
		if mr.Author.ID != user.ID || mr.ProjectID != g.ProjectID {
			return fmt.Errorf("MR принадлежит другому владельцу")
		}
		if p.MRIID != 0 && p.MRIID != mr.IID {
			return fmt.Errorf("MR identity изменилась")
		}
		p.MRIID = mr.IID
	}
	remote, err := c.branch(ctx, g, r.Branch)
	if err != nil && !strings.Contains(err.Error(), "HTTP 404") {
		return err
	}
	if newPublication && remote != "" {
		return fmt.Errorf("source branch уже существует")
	}
	if remote != "" && remote != r.CandidateSHA && remote != p.CandidateSHA && remote != p.ExpectedRemoteSHA {
		return fmt.Errorf("remote source branch изменилась: %s", remote)
	}
	if p.CandidateSHA != r.CandidateSHA {
		p.OperationID = contract.ID()
		p.ExpectedRemoteSHA = remote
		p.CandidateSHA = r.CandidateSHA
	}
	p.Ready = false
	p.StaleReason = ""
	p.Status = "intent"
	if err = c.save(ctx, r.ID, p); err != nil {
		return err
	}
	if remote != r.CandidateSHA {
		askpass := filepath.Join(c.Store.RunDir(r.ID), "execution", "git-askpass.sh")
		if err = process.Atomic(askpass, []byte("#!/bin/sh\ncase \"$1\" in *Username*) printf '%s' oauth2 ;; *) printf '%s' \"$REVIEWLOOP_GIT_TOKEN\" ;; esac\n"), 0700); err != nil {
			return err
		}
		env := process.Env(map[string]string{"GIT_ASKPASS": askpass, "GIT_TERMINAL_PROMPT": "0", "REVIEWLOOP_GIT_TOKEN": os.Getenv(g.AuthEnv), "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"})
		result, pushErr := process.Execute(ctx, filepath.Join(c.Store.RunDir(r.ID), "execution"), process.Request{ID: contract.ID(), Argv: []string{"git", "-c", "core.hooksPath=/dev/null", "-c", "credential.helper=", "push", "--force-with-lease=refs/heads/" + r.Branch + ":" + p.ExpectedRemoteSHA, project.RepoURL, r.CandidateSHA + ":refs/heads/" + r.Branch}, Dir: filepath.Join(c.Store.RunDir(r.ID), "work"), Env: env, Timeout: 2 * time.Minute})
		_ = result
		remote, err = c.branch(ctx, g, r.Branch)
		if err != nil || remote != r.CandidateSHA {
			return fmt.Errorf("push outcome_unknown: %v; readback: %v", pushErr, err)
		}
	}
	if p.MRIID == 0 {
		var mr MR
		err = c.request(ctx, g, "POST", projectPath(g)+"/merge_requests", map[string]any{"source_branch": r.Branch, "target_branch": g.TargetBranch, "title": "Draft: " + r.Key, "description": r.Task + "\n\nVerified candidate `" + r.CandidateSHA + "`"}, &mr)
		if err != nil {
			return fmt.Errorf("outcome_unknown: создание MR требует readback: %w", err)
		}
		p.MRIID = mr.IID
	}
	mr, err := c.readMR(ctx, r, p)
	if err != nil {
		return err
	}
	p.MRURL = mr.URL
	p.Status = "published"
	return c.save(ctx, r.ID, p)
}
func (c *Client) save(ctx context.Context, id string, p *contract.Publication) error {
	return c.Store.Update(ctx, id, func(r *contract.Run) error {
		if r.Status != "running" && r.Status != "delivered" {
			return context.Canceled
		}
		copy := *p
		r.Publication = &copy
		return nil
	})
}
func (c *Client) readMR(ctx context.Context, r contract.Run, p *contract.Publication) (MR, error) {
	var mr MR
	g := r.Profile.GitLab
	err := c.request(ctx, g, "GET", projectPath(g)+"/merge_requests/"+strconv.Itoa(p.MRIID)+"?with_merge_status_recheck=true", nil, &mr)
	if err != nil {
		return mr, err
	}
	if mr.ProjectID != g.ProjectID || mr.IID != p.MRIID || mr.Author.ID != p.UserID || mr.Source != r.Branch || mr.Target != g.TargetBranch || mr.State != "opened" || mr.SHA != r.CandidateSHA || !sameOrigin(mr.URL, g.BaseURL) {
		return mr, fmt.Errorf("MR identity, владелец или SHA не совпадает")
	}
	return mr, nil
}
func (c *Client) Observe(ctx context.Context, r contract.Run, ready bool) (bool, error) {
	g := r.Profile.GitLab
	p := r.Publication
	if p == nil || g == nil {
		return false, fmt.Errorf("отсутствует публикация")
	}
	mr, err := c.readMR(ctx, r, p)
	if err != nil {
		return false, err
	}
	p.Ready = false
	p.MergeStatus = mr.MergeStatus
	p.StaleReason = ""
	sha, err := c.branch(ctx, g, r.Branch)
	if err != nil || sha != r.CandidateSHA {
		return false, fmt.Errorf("source SHA изменился")
	}
	target, err := c.branch(ctx, g, g.TargetBranch)
	if err != nil {
		return false, err
	}
	if target != p.TargetSHA && g.TargetPolicy == "require_same_target" {
		return false, fmt.Errorf("target изменился")
	}
	var pipelines []Pipeline
	if err = c.request(ctx, g, "GET", projectPath(g)+"/merge_requests/"+strconv.Itoa(p.MRIID)+"/pipelines?per_page=100", nil, &pipelines); err != nil {
		return false, err
	}
	var chosen *Pipeline
	for i := range pipelines {
		pipeline := &pipelines[i]
		if g.PipelineKind == "branch" && pipeline.SHA == r.CandidateSHA && pipeline.Ref == r.Branch {
			chosen = pipeline
			break
		}
		if g.PipelineKind == "merged_result" && pipeline.Source == "merge_request_event" {
			var commit struct {
				Parents []string `json:"parent_ids"`
			}
			if err = c.request(ctx, g, "GET", projectPath(g)+"/repository/commits/"+url.PathEscape(pipeline.SHA), nil, &commit); err != nil {
				return false, err
			}
			if len(commit.Parents) == 2 && ((commit.Parents[0] == target && commit.Parents[1] == r.CandidateSHA) || (commit.Parents[1] == target && commit.Parents[0] == r.CandidateSHA)) {
				chosen = pipeline
				break
			}
		}
	}
	if chosen == nil {
		p.Status = "waiting"
		p.PipelineID = 0
		p.PipelineSHA = ""
		p.Jobs = nil
		p.ObservedAt = contract.Now()
		return false, c.save(ctx, r.ID, p)
	}
	expected := *chosen
	chosen = &Pipeline{}
	if err = c.request(ctx, g, "GET", projectPath(g)+"/pipelines/"+strconv.Itoa(expected.ID), nil, chosen); err != nil {
		return false, err
	}
	if chosen.ID != expected.ID || chosen.SHA != expected.SHA || (g.PipelineKind == "branch" && chosen.Ref != r.Branch) {
		return false, contract.Fail("evidence_stale", "GitLab вернул другой pipeline или SHA")
	}
	p.PipelineID = chosen.ID
	p.PipelineSHA = chosen.SHA
	p.TargetSHA = target
	p.Status = chosen.Status
	p.Jobs = nil
	p.ObservedAt = contract.Now()
	if !r.RefreshOnly && (chosen.Status == "failed" || chosen.Status == "canceled") {
		p.Ready = false
		if err = c.save(ctx, r.ID, p); err != nil {
			return false, err
		}
		secrets := workspace.Secrets(r.Profile)
		summary := fmt.Sprintf("CI %s: pipeline %d", chosen.Status, chosen.ID)
		var jobs []pipelineJob
		if err = c.request(ctx, g, "GET", fmt.Sprintf("%s/pipelines/%d/jobs?include_retried=false&per_page=100", projectPath(g), chosen.ID), nil, &jobs); err != nil {
			return false, err
		}
		for _, job := range jobs {
			if job.Status != "failed" {
				continue
			}
			var trace []byte
			if err = c.request(ctx, g, "GET", fmt.Sprintf("%s/jobs/%d/trace", projectPath(g), job.ID), nil, &trace); err != nil {
				return false, err
			}
			trace = []byte(process.Redact(string(trace), secrets))
			if len(trace) > 64<<10 {
				trace = trace[:64<<10]
				trace = append(trace, []byte("\n[truncated]")...)
			}
			summary += "\nJob " + job.Name + "\n" + string(trace)
		}
		summary = process.Redact(summary, secrets)
		artifact, err := c.Store.File(r.ID, "", "ci_failure", []byte(summary), secrets)
		if err != nil {
			return false, err
		}
		if err = c.Store.Register(ctx, artifact); err != nil {
			return false, err
		}
		return false, &contract.Error{Code: "ci_failed", Message: summary, Details: artifact.ID}
	}
	states, all, err := c.requiredJobs(ctx, g, *chosen)
	if err != nil {
		return false, err
	}
	p.Jobs = states
	if r.RefreshOnly {
		p.Ready = all && !mr.Draft && mergeAllowed(mr.MergeStatus)
		return p.Ready, nil
	}
	if all && ready {
		if mergePending(mr.MergeStatus) {
			return false, c.save(ctx, r.ID, p)
		}
		if mr.Draft {
			title := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(mr.Title, "Draft:"), "WIP:"))
			if err = c.request(ctx, g, "PUT", projectPath(g)+"/merge_requests/"+strconv.Itoa(p.MRIID), map[string]any{"title": title}, nil); err != nil {
				return false, err
			}
			mr, err = c.readMR(ctx, r, p)
			if err != nil {
				return false, err
			}
			if mr.Draft {
				return false, fmt.Errorf("MR остался draft")
			}
		}
		p.MergeStatus = mr.MergeStatus
		if mergePending(mr.MergeStatus) {
			return false, c.save(ctx, r.ID, p)
		}
		if !mergeAllowed(mr.MergeStatus) {
			return false, fmt.Errorf("MR merge status: %s", mr.MergeStatus)
		}
		p.Ready = true
	}
	if !all {
		p.Ready = false
	}
	if err = c.save(ctx, r.ID, p); err != nil {
		return false, err
	}
	return all, nil
}

// GitLab approvals remain a human action. A CI blocker is never ready.
func mergeAllowed(status string) bool {
	return status == "mergeable" || status == "not_approved"
}

func mergePending(status string) bool {
	switch status {
	case "ci_must_pass", "ci_still_running", "checking", "preparing", "approvals_syncing", "security_policy_pipeline_check":
		return true
	}
	return false
}
