package publication

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	BeforeReady func(context.Context, contract.Run) error
	Store       *store.Store
	HTTP        *http.Client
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
	point := "gitlab.create"
	if method == "PUT" {
		point = "gitlab.ready"
		if fields, ok := body.(map[string]any); ok && strings.HasPrefix(fmt.Sprint(fields["title"]), "Draft:") {
			point = "gitlab.draft"
		}
	}
	resp, err := c.Store.Fault.HTTP(point, c.HTTP, req)
	if err != nil {
		if method == "GET" && ctx.Err() == nil {
			return contract.Fail("ci_transient", err.Error())
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := fmt.Sprintf("GitLab HTTP %d", resp.StatusCode)
		if method == "GET" && (resp.StatusCode == 429 || resp.StatusCode >= 500) {
			return contract.Fail("ci_transient", msg)
		}
		return fmt.Errorf("%s", msg)
	}
	limit := int64(4 << 20)
	if _, ok := out.(*[]byte); ok {
		limit = 32 << 20
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		if method == "GET" {
			return contract.Fail("ci_transient", err.Error())
		}
		return err
	}
	if int64(len(data)) > limit {
		return contract.Fail("ci_unknown", "GitLab response too large")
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
	SourceProjectID int    `json:"source_project_id"`
	TargetProjectID int    `json:"target_project_id"`
	IID             int    `json:"iid"`
	ProjectID       int    `json:"project_id"`
	Source          string `json:"source_branch"`
	Target          string `json:"target_branch"`
	State           string `json:"state"`
	SHA             string `json:"sha"`
	URL             string `json:"web_url"`
	Title           string `json:"title"`
	Draft           bool   `json:"draft"`
	MergeStatus     string `json:"detailed_merge_status"`
	Author          struct {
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
	if g.SyncTarget && target != r.BaseSHA {
		return contract.Fail("evidence_stale", "target moved before push")
	}
	if p.TargetSHA != "" && target != p.TargetSHA && g.TargetPolicy == "require_same_target" {
		return fmt.Errorf("target изменился")
	}
	p.TargetSHA = target
	var existing []MR
	state := "opened"
	if !newPublication && p.MRIID == 0 {
		// A lost create response may belong to an MR already closed or merged.
		state = "all"
	}
	query := "?scope=all&state=" + state + "&source_branch=" + url.QueryEscape(r.Branch) + "&target_branch=" + url.QueryEscape(g.TargetBranch)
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
		if mr.Source != r.Branch || mr.Target != g.TargetBranch || mr.State != "opened" || mr.Author.ID != user.ID || mr.ProjectID != g.ProjectID || mr.SourceProjectID != g.ProjectID || mr.TargetProjectID != g.ProjectID || mr.IID < 1 || mr.Author.ID < 1 {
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
	// Only an unresolved push may still be at its recorded pre-push SHA.
	if !newPublication && remote != p.CandidateSHA && !(p.Status == "intent" && remote == p.ExpectedRemoteSHA) {
		return contract.Fail("evidence_stale", "remote source branch changed or disappeared")
	}
	if p.MRIID != 0 && (len(existing) != 1 || remote == "") {
		return contract.Fail("evidence_stale", "published MR is no longer open or its branch disappeared")
	}
	if p.CandidateSHA != r.CandidateSHA {
		p.OperationID = contract.ID()
		p.ExpectedRemoteSHA = remote
		// A retry can still find the old MR head after persisting intent.
		if remote == p.CandidateSHA {
			p.PriorDelivery = r.DeliveryTime()
		}
		p.DeliveredAt = ""
		p.ReadyPending = false
		p.CandidateSHA = r.CandidateSHA
	}
	p.Ready = false
	p.StaleReason = ""
	p.Status = "intent"
	if err = c.save(ctx, r.ID, p); err != nil {
		return err
	}
	if remote != r.CandidateSHA {
		if p.MRIID != 0 {
			prior := r
			prior.CandidateSHA = remote
			if err = c.ensureDraft(ctx, prior, p); err != nil {
				return err
			}
			if len(g.ReviewerIDs) > 0 {
				old := *p
				old.CandidateSHA = remote
				old.DeliveredAt = p.PriorDelivery
				prior.Publication = &old
				notes, err := c.feedback(ctx, prior, true)
				if err != nil {
					return err
				}
				if len(notes) > 0 {
					return &FeedbackChanged{Notes: notes}
				}
			}
		}
		env, err := gitEnvironment(c.Store.RunDir(r.ID), g)
		if err != nil {
			return err
		}
		pushErr := c.Store.Fault.Do("git.push", func() error {
			_, err := process.Execute(ctx, filepath.Join(c.Store.RunDir(r.ID), "execution"), process.Request{ID: contract.ID(), Argv: []string{"git", "-c", "core.hooksPath=/dev/null", "-c", "credential.helper=", "push", "--force-with-lease=refs/heads/" + r.Branch + ":" + p.ExpectedRemoteSHA, project.RepoURL, r.CandidateSHA + ":refs/heads/" + r.Branch}, Dir: filepath.Join(c.Store.RunDir(r.ID), "work"), Env: env, Timeout: 2 * time.Minute})
			return err
		})
		remote, err = c.branch(ctx, g, r.Branch)
		if err != nil || remote != r.CandidateSHA {
			return fmt.Errorf("push outcome_unknown: %v; readback: %v", pushErr, err)
		}
	}
	if p.MRIID == 0 {
		description := r.Task
		if len(r.Documents) > 0 {
			description = r.Documents[0].URL
		}
		var mr MR
		err = c.request(ctx, g, "POST", projectPath(g)+"/merge_requests", map[string]any{"source_branch": r.Branch, "target_branch": g.TargetBranch, "title": "Draft: " + r.Key, "description": description + "\n\nVerified candidate `" + r.CandidateSHA + "`"}, &mr)
		if err != nil {
			return fmt.Errorf("outcome_unknown: создание MR требует readback: %w", err)
		}
		p.MRIID = mr.IID
	}
	mr, err := c.readMR(ctx, r, p)
	if err != nil {
		return err
	}
	p.PriorDelivery = ""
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
func (c *Client) ownedMR(ctx context.Context, r contract.Run, p *contract.Publication) (MR, error) {
	var mr MR
	g := r.Profile.GitLab
	err := c.request(ctx, g, "GET", projectPath(g)+"/merge_requests/"+strconv.Itoa(p.MRIID)+"?with_merge_status_recheck=true", nil, &mr)
	if err != nil {
		return mr, err
	}
	if mr.ProjectID != g.ProjectID || mr.SourceProjectID != g.ProjectID || mr.TargetProjectID != g.ProjectID || mr.IID < 1 || mr.Author.ID < 1 || mr.IID != p.MRIID || mr.Author.ID != p.UserID || mr.Source != r.Branch || mr.Target != g.TargetBranch || mr.State != "opened" || (p.MRURL != "" && mr.URL != p.MRURL) || !sameOrigin(mr.URL, g.BaseURL) {
		return mr, contract.Fail("evidence_stale", "MR identity or owner changed")
	}
	return mr, nil
}

func (c *Client) readMR(ctx context.Context, r contract.Run, p *contract.Publication) (MR, error) {
	mr, err := c.ownedMR(ctx, r, p)
	if err == nil && mr.SHA != r.CandidateSHA {
		return mr, contract.Fail("evidence_stale", "MR head changed")
	}
	return mr, err
}

func (c *Client) ensureDraft(ctx context.Context, r contract.Run, p *contract.Publication) error {
	mr, err := c.readMR(ctx, r, p)
	if err != nil || mr.Draft {
		return err
	}
	if strings.TrimSpace(mr.Title) == "" {
		return contract.Fail("evidence_stale", "Missing MR title")
	}
	g := r.Profile.GitLab
	writeErr := c.request(ctx, g, "PUT", projectPath(g)+"/merge_requests/"+strconv.Itoa(p.MRIID), map[string]any{"title": "Draft: " + mr.Title}, nil)
	mr, err = c.readMR(ctx, r, p)
	if err != nil {
		return err
	}
	if !mr.Draft {
		if writeErr != nil {
			return fmt.Errorf("Draft not confirmed: %w", writeErr)
		}
		return contract.Fail("evidence_stale", "GitLab did not confirm Draft")
	}
	return nil
}

// A title PUT has no SHA lease. Reconfirm ownership before compensating
// even when the head moved or the response was lost.
func (c *Client) restoreDraft(ctx context.Context, r contract.Run, cause error) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	mr, err := c.ownedMR(cleanup, r, r.Publication)
	if err == nil && !mr.Draft {
		r.CandidateSHA = mr.SHA
		err = c.ensureDraft(cleanup, r, r.Publication)
	}
	if err != nil {
		if cause == nil {
			return fmt.Errorf("Draft restoration unconfirmed: %w", err)
		}
		return fmt.Errorf("%w (Draft restoration unconfirmed: %v)", cause, err)
	}
	r.Publication.ReadyPending = false
	return cause
}

// ReconcileDraft compensates only a controller-owned Ready PUT. The saved
// intent survives a failed readback and is retried on restart.
func (c *Client) ReconcileDraft(ctx context.Context, id string) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	r, err := c.Store.Get(cleanup, id)
	if err != nil || r.Publication == nil || !r.Publication.ReadyPending || r.Status == "delivered" || r.RefreshOnly {
		return err
	}
	if r.Profile.GitLab == nil || r.Publication.MRIID < 1 {
		return contract.Fail("evidence_stale", "Missing MR identity for Draft recovery")
	}
	if err = c.restoreDraft(cleanup, r, nil); err != nil {
		return err
	}
	return c.Store.Update(cleanup, id, func(cur *contract.Run) error {
		if cur.Revision != r.Revision {
			return contract.Fail("evidence_stale", "Run changed during Draft recovery")
		}
		cur.Publication.Ready = false
		cur.Publication.ReadyPending = false
		return nil
	})
}

func (c *Client) checkTarget(ctx context.Context, g *contract.GitLab, expected string) error {
	head, err := c.branch(ctx, g, g.TargetBranch)
	if err != nil {
		return err
	}
	if head == "" || head != expected {
		return contract.Fail("evidence_stale", "Target changed during verification")
	}
	return nil
}

func (c *Client) recheckRefs(ctx context.Context, r contract.Run) (MR, error) {
	g, p := r.Profile.GitLab, r.Publication
	if err := c.checkTarget(ctx, g, p.TargetSHA); err != nil {
		return MR{}, err
	}
	head, err := c.branch(ctx, g, r.Branch)
	if err != nil {
		return MR{}, err
	}
	if head != r.CandidateSHA || p.CandidateSHA != head {
		return MR{}, contract.Fail("evidence_stale", "Source changed during verification")
	}
	return c.readMR(ctx, r, p)
}

// ConfirmDelivery runs after local evidence preparation, just before the
// terminal store transaction. Never bless a different remote snapshot.
func (c *Client) ConfirmDelivery(ctx context.Context, r contract.Run) error {
	p := r.Publication
	if p == nil || !p.Ready || p.CandidateSHA != r.CandidateSHA {
		return contract.Fail("evidence_stale", "Missing verified publication")
	}
	err := c.confirmCI(ctx, r, p, true)
	if err == nil && p.MRIID == 0 {
		err = c.checkTarget(ctx, r.Profile.GitLab, r.CandidateSHA)
	} else if err == nil {
		var mr MR
		mr, err = c.recheckRefs(ctx, r)
		if err == nil && (mr.Draft || !mergeAllowed(mr.MergeStatus)) {
			err = contract.Fail("evidence_stale", "MR no longer ready")
		}
	}
	if err == nil {
		return nil
	}
	return c.withholdDelivery(ctx, r, err)
}

// Revoke provisional evidence and compensate even if verification timed out.
func (c *Client) withholdDelivery(ctx context.Context, r contract.Run, cause error) error {
	p := r.Publication
	p.Ready = false
	p.StaleReason = cause.Error()
	if p.MRIID != 0 {
		cause = c.restoreDraft(ctx, r, cause)
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := c.save(cleanup, r.ID, p); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// Delivery can be followed by an external merge. Never infer that from a
// vanished source branch or from the local delivery gate alone.
func (c *Client) CheckMerge(ctx context.Context, r contract.Run) (MR, error) {
	p, g := r.Publication, r.Profile.GitLab
	var mr MR
	if err := c.request(ctx, g, "GET", projectPath(g)+"/merge_requests/"+strconv.Itoa(p.MRIID), nil, &mr); err != nil {
		return MR{}, err
	}
	if mr.ProjectID != g.ProjectID || mr.SourceProjectID != g.ProjectID || mr.TargetProjectID != g.ProjectID || mr.IID != p.MRIID || mr.Author.ID != p.UserID || mr.Source != r.Branch || mr.Target != g.TargetBranch || mr.SHA != r.CandidateSHA || mr.URL != p.MRURL {
		return MR{}, contract.Fail("evidence_stale", "MR identity changed")
	}
	return mr, nil
}

func (mr MR) Reviewable() bool {
	return mr.State == "opened" && !mr.Draft && mergeAllowed(mr.MergeStatus)
}
func (c *Client) Observe(ctx context.Context, r contract.Run, ready bool) (bool, error) {
	return c.observe(ctx, r, ready, true)
}
func (c *Client) observe(ctx context.Context, r contract.Run, ready, canWrite bool) (bool, error) {
	g := r.Profile.GitLab
	p := r.Publication
	if p == nil || g == nil {
		return false, fmt.Errorf("отсутствует публикация")
	}
	p.Ready = false
	mr, err := c.readMR(ctx, r, p)
	if err != nil {
		return false, err
	}
	if mr.Draft {
		p.ReadyPending = false
	}
	p.MergeStatus = mr.MergeStatus
	p.StaleReason = ""
	sha, err := c.branch(ctx, g, r.Branch)
	if err != nil {
		return false, err
	}
	if sha != r.CandidateSHA {
		return false, contract.Fail("evidence_stale", "source SHA изменился")
	}
	target, err := c.branch(ctx, g, g.TargetBranch)
	if err != nil {
		return false, err
	}
	if target == "" || g.SyncTarget && target != r.BaseSHA || target != p.TargetSHA && (!canWrite || g.TargetPolicy == "require_same_target") {
		p.StaleReason = "target изменился"
		if !r.RefreshOnly {
			if err = c.save(ctx, r.ID, p); err != nil {
				return false, err
			}
		}
		return false, contract.Fail("evidence_stale", p.StaleReason)
	}
	p.Evidence = nil
	p.Outcome = "pending"
	// A title PUT can start another pipeline. A missing required job
	// initially produces a pending observation, not an error.
	wait := func() (bool, error) {
		if r.RefreshOnly {
			return false, nil
		}
		if !mr.Draft && p.ReadyPending {
			if err := c.restoreDraft(ctx, r, nil); err != nil {
				return false, err
			}
			p.ReadyPending = false
		}
		return false, c.save(ctx, r.ID, p)
	}
	chosen, err := c.latestPipeline(ctx, r, p.MRIID, target)
	if err != nil {
		return false, err
	}
	if chosen == nil {
		p.Status = "waiting"
		p.PipelineID = 0
		p.PipelineSHA = ""
		p.Jobs = nil
		p.ObservedAt = contract.Now()
		return wait()
	}
	pipeline, err := c.pipelineDetail(ctx, r, *chosen, false)
	if err != nil {
		return false, err
	}
	chosen = &pipeline
	p.PipelineID = chosen.ID
	p.PipelineSHA = chosen.SHA
	p.TargetSHA = target
	p.Status = chosen.Status
	p.Jobs = nil
	p.ObservedAt = contract.Now()
	jobs, err := c.graph(ctx, g, *chosen)
	if err != nil {
		var ce *contract.Error
		if errors.As(err, &ce) && ce.Code == "ci_graph_pending" {
			return wait()
		}
		return false, err
	}
	v := selectJobs(g, *chosen, jobs)
	p.Jobs = v.states
	p.Evidence = v.evidence
	p.Outcome = v.outcome
	all := v.outcome == "passed"
	if !r.RefreshOnly && !all {
		if _, err = wait(); err != nil {
			return false, err
		}
		switch v.outcome {
		case "code_failure":
			return false, c.failure(ctx, r, v.failed)
		case "pending":
			return false, nil
		default:
			return false, contract.Fail("ci_"+v.outcome, "GitLab CI: "+v.outcome)
		}
	}
	if all && (ready || r.RefreshOnly) {
		// Jobs can be retried on the same SHA. Check them again before
		// removing Draft, then verify pipeline identity after graph reads.
		err = c.confirmCI(ctx, r, p, ready && canWrite && mr.Draft && !r.RefreshOnly)
		if err == nil {
			mr, err = c.recheckRefs(ctx, r)
		}
		if err != nil {
			p.StaleReason = err.Error()
			if !r.RefreshOnly {
				if saveErr := c.save(ctx, r.ID, p); saveErr != nil {
					return false, saveErr
				}
			}
			return false, err
		}
		p.MergeStatus = mr.MergeStatus
	}
	if r.RefreshOnly {
		p.Ready = all && !mr.Draft && mergeAllowed(mr.MergeStatus)
		return p.Ready, nil
	}
	if all && ready {
		if mergePending(mr.MergeStatus) {
			return false, c.save(ctx, r.ID, p)
		}
		if mr.Draft {
			if !canWrite {
				return false, c.save(ctx, r.ID, p)
			}
			// Persist the intent across polling, cancellation and restart.
			p.ReadyPending = true
			if err = c.save(ctx, r.ID, p); err != nil {
				return false, err
			}
			title := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(mr.Title, "Draft:"), "WIP:"))
			if err = c.request(ctx, g, "PUT", projectPath(g)+"/merge_requests/"+strconv.Itoa(p.MRIID), map[string]any{"title": title}, nil); err != nil {
				return false, c.withholdDelivery(ctx, r, err)
			}
			ok, err := c.observe(ctx, r, ready, false)
			if err != nil {
				return false, c.withholdDelivery(ctx, r, err)
			}
			return ok, nil
		}
		if !mergeAllowed(mr.MergeStatus) {
			return false, fmt.Errorf("MR merge status: %s", mr.MergeStatus)
		}
		// Keep the PUT intent until the delivery transaction commits.
		p.Ready = true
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

func gitEnvironment(dir string, g *contract.GitLab) ([]string, error) {
	askpass := filepath.Join(dir, "execution", "git-askpass.sh")
	if err := process.Atomic(askpass, []byte("#!/bin/sh\ncase \"$1\" in *Username*) printf '%s' oauth2 ;; *) printf '%s' \"$REVIEWLOOP_GIT_TOKEN\" ;; esac\n"), 0700); err != nil {
		return nil, err
	}
	env := process.Env(map[string]string{"GIT_ASKPASS": askpass, "GIT_TERMINAL_PROMPT": "0", "REVIEWLOOP_GIT_TOKEN": os.Getenv(g.AuthEnv), "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"})
	return env, nil
}
