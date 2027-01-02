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
	return c.requestHeaders(ctx, g, method, path, body, out, nil)
}

func (c *Client) requestHeaders(ctx context.Context, g *contract.GitLab, method, path string, body, out any, headers *http.Header) error {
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
	if headers != nil {
		*headers = resp.Header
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
	NodeID          string `json:"-"`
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
func (c *Client) identity(ctx context.Context, g *contract.GitLab) (int, string, error) {
	var user struct {
		ID int `json:"id"`
	}
	if err := c.request(ctx, g, "GET", "/user", nil, &user); err != nil {
		return 0, "", err
	}
	var project struct {
		ID      int    `json:"id"`
		RepoURL string `json:"http_url_to_repo"`
	}
	if err := c.request(ctx, g, "GET", projectPath(g), nil, &project); err != nil {
		return 0, "", err
	}
	if project.ID != g.ProjectID || !sameOrigin(project.RepoURL, g.BaseURL) {
		return 0, "", fmt.Errorf("проект или origin GitLab не совпадает")
	}
	return user.ID, project.RepoURL, nil
}
func (c *Client) Publish(ctx context.Context, r contract.Run) error {
	g := r.Profile.Forge()
	if err := r.Profile.Validate(true); err != nil {
		return err
	}
	if err := workspace.Clean(ctx, filepath.Join(c.Store.RunDir(r.ID), "work"), r.CandidateSHA, r.Branch); err != nil {
		return err
	}
	if _, err := workspace.Git(ctx, filepath.Join(c.Store.RunDir(r.ID), "work"), "merge-base", "--is-ancestor", r.BaseSHA, r.CandidateSHA); err != nil {
		return contract.Fail("evidence_stale", "Candidate does not descend from the reviewed base")
	}
	remoteAPI := c.backend(g)
	userID, repoURL, err := remoteAPI.identity(ctx, g)
	if err != nil {
		return err
	}
	if userID < 1 {
		return fmt.Errorf("invalid publication owner")
	}
	p := r.Publication
	newPublication := p == nil
	if p == nil {
		p = &contract.Publication{OperationID: contract.ID(), UserID: userID, Jobs: map[string]string{}}
	}
	if p.UserID != userID {
		return fmt.Errorf("изменился владелец публикации")
	}
	target, err := c.backend(g).branch(ctx, g, g.TargetBranch)
	if err != nil {
		return err
	}
	if err := c.reviewedBase(ctx, r, target); err != nil {
		return err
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
	if err = remoteAPI.list(ctx, g, r.Branch, state, &existing); err != nil {
		return err
	}
	if len(existing) > 1 {
		return fmt.Errorf("outcome_unknown: несколько MR для ветки")
	}
	if newPublication && len(existing) > 0 {
		return fmt.Errorf("ветка уже связана с MR другого запуска")
	}
	for _, mr := range existing {
		if mr.Source != r.Branch || mr.Target != g.TargetBranch || mr.State != "opened" || mr.Author.ID != userID || mr.ProjectID != g.ProjectID || mr.SourceProjectID != g.ProjectID || mr.TargetProjectID != g.ProjectID || mr.IID < 1 || mr.Author.ID < 1 {
			return fmt.Errorf("MR принадлежит другому владельцу")
		}
		if p.MRIID != 0 && p.MRIID != mr.IID {
			return fmt.Errorf("MR identity изменилась")
		}
		p.MRIID = mr.IID
	}
	remote, err := c.backend(g).branch(ctx, g, r.Branch)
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
	// An unchanged workspace peer can have its own new review requests.
	// Drain them while still in Draft, even if no push is needed.
	if p.MRIID != 0 && (remote != r.CandidateSHA || r.Member != nil) {
		prior := r
		prior.CandidateSHA = remote
		if err = c.ensureDraft(ctx, prior, p); err != nil {
			return err
		}
		if len(g.ReviewerIDs) > 0 {
			old := *p
			old.CandidateSHA = remote
			if remote != r.CandidateSHA {
				old.DeliveredAt = p.PriorDelivery
			}
			prior.Publication = &old
			notes, err := c.feedback(ctx, prior, beforePush)
			if err != nil {
				return err
			}
			if len(notes) > 0 {
				return c.holdFeedback(prior, notes)
			}
		}
	}
	if remote != r.CandidateSHA {
		if err := c.checkTarget(ctx, g, target); err != nil {
			return err
		}
		env, err := gitEnvironment(c.Store.RunDir(r.ID), g)
		if err != nil {
			return err
		}
		pushErr := c.Store.Fault.Do("git.push", func() error {
			_, err := process.Execute(ctx, filepath.Join(c.Store.RunDir(r.ID), "execution"), process.Request{ID: contract.ID(), Argv: []string{"git", "-c", "core.hooksPath=/dev/null", "-c", "credential.helper=", "push", "--force-with-lease=refs/heads/" + r.Branch + ":" + p.ExpectedRemoteSHA, repoURL, r.CandidateSHA + ":refs/heads/" + r.Branch}, Dir: filepath.Join(c.Store.RunDir(r.ID), "work"), Env: env, Timeout: 2 * time.Minute})
			return err
		})
		remote, err = c.backend(g).branch(ctx, g, r.Branch)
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
		err = remoteAPI.create(ctx, g, r, description+"\n\nVerified candidate `"+r.CandidateSHA+"`", &mr)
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
		if r.Status != "running" && r.Status != "delivered" && r.Status != "workspace_ci" {
			return context.Canceled
		}
		copy := *p
		r.Publication = &copy
		return nil
	})
}
func (c *Client) ownedMR(ctx context.Context, r contract.Run, p *contract.Publication) (MR, error) {
	var mr MR
	g := r.Profile.Forge()
	err := c.backend(g).get(ctx, g, p.MRIID, &mr)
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
	g := r.Profile.Forge()
	writeErr := c.backend(g).draft(ctx, g, mr, true)
	mr, err = c.readMR(ctx, r, p)
	if err != nil {
		return err
	}
	if !mr.Draft {
		if writeErr != nil {
			return fmt.Errorf("Draft not confirmed: %w", writeErr)
		}
		return contract.Fail("evidence_stale", "Remote did not confirm Draft")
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
	if r.Profile.Forge() == nil || r.Publication.MRIID < 1 {
		return contract.Fail("evidence_stale", "Missing MR identity for Draft recovery")
	}
	if r.FeedbackOperation != "" {
		// This is a newly accepted review request, not compensation
		// for a provisional Ready PUT. Require the exact reviewed SHA.
		err = c.ensureDraft(cleanup, r, r.Publication)
	} else {
		err = c.restoreDraft(cleanup, r, nil)
	}
	if err != nil {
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
	head, err := c.backend(g).branch(ctx, g, g.TargetBranch)
	if err != nil {
		return err
	}
	if head == "" || head != expected {
		return contract.Fail("evidence_stale", "Target changed during verification")
	}
	return nil
}

func (c *Client) recheckRefs(ctx context.Context, r contract.Run) (MR, error) {
	g, p := r.Profile.Forge(), r.Publication
	if err := c.reviewedBase(ctx, r, p.TargetSHA); err != nil {
		return MR{}, err
	}
	if err := c.checkTarget(ctx, g, p.TargetSHA); err != nil {
		return MR{}, err
	}
	head, err := c.backend(g).branch(ctx, g, r.Branch)
	if err != nil {
		return MR{}, err
	}
	if head != r.CandidateSHA || p.CandidateSHA != head {
		return MR{}, contract.Fail("evidence_stale", "Source changed during verification")
	}
	return c.readMR(ctx, r, p)
}

func (c *Client) checkReadyMR(ctx context.Context, r contract.Run) error {
	mr, err := c.recheckRefs(ctx, r)
	if err != nil {
		return err
	}
	if mr.Draft || !mergeAllowed(mr.MergeStatus) {
		return contract.Fail("evidence_stale", "MR no longer ready")
	}
	return nil
}

// CheckWorkspaceDelivery runs after every member's full verification.
// Finish expensive job graph reads before comparing the latest pipelines
// and refs. The coordinator retains all Ready intents until the group commits.
func (c *Client) CheckWorkspaceDelivery(ctx context.Context, runs []contract.Run) error {
	checks := []func(context.Context, contract.Run) error{
		func(ctx context.Context, r contract.Run) error {
			p, g := r.Publication, r.Profile.GitLab
			if p == nil || !p.Ready || p.Outcome != "passed" || p.CandidateSHA != r.CandidateSHA || p.MRIID < 1 || g == nil || g.SkipCI {
				return contract.Fail("evidence_stale", "Missing workspace delivery evidence")
			}
			return c.confirmJobs(ctx, g, p)
		},
		func(ctx context.Context, r contract.Run) error { return c.confirmCI(ctx, r, r.Publication, false) },
		c.CheckFeedback,
		c.checkReadyMR,
	}
	for _, check := range checks {
		for _, r := range runs {
			if r.Member.Merged {
				continue
			}
			if err := check(ctx, r); err != nil {
				return fmt.Errorf("%s: %w", r.Member.Name, err)
			}
		}
	}
	return nil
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
		err = c.checkTarget(ctx, r.Profile.Forge(), r.CandidateSHA)
	} else if err == nil {
		err = c.checkReadyMR(ctx, r)
	}
	if err == nil && p.MRIID != 0 {
		err = c.CheckFeedback(ctx, r)
	}
	var late *FeedbackChanged
	if err == nil || errors.As(err, &late) {
		// The owner must commit the notes alongside the existing Ready
		// intent before attempting any external compensation.
		return err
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
	p, g := r.Publication, r.Profile.Forge()
	var mr MR
	if err := c.backend(g).get(ctx, g, p.MRIID, &mr); err != nil {
		return MR{}, err
	}
	if p.CandidateSHA != r.CandidateSHA || p.MRIID < 1 || p.UserID < 1 || !sameOrigin(mr.URL, g.BaseURL) || mr.ProjectID != g.ProjectID || mr.SourceProjectID != g.ProjectID || mr.TargetProjectID != g.ProjectID || mr.IID != p.MRIID || mr.Author.ID != p.UserID || mr.Source != r.Branch || mr.Target != g.TargetBranch || mr.SHA != r.CandidateSHA || mr.URL != p.MRURL {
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
	g := r.Profile.Forge()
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
	sha, err := c.backend(g).branch(ctx, g, r.Branch)
	if err != nil {
		return false, err
	}
	if sha != r.CandidateSHA {
		return false, contract.Fail("evidence_stale", "source SHA изменился")
	}
	target, err := c.backend(g).branch(ctx, g, g.TargetBranch)
	if err != nil {
		return false, err
	}
	if target != p.TargetSHA && (!canWrite || g.TargetPolicy == "require_same_target") {
		p.StaleReason = "target изменился"
		if !r.RefreshOnly {
			if err = c.save(ctx, r.ID, p); err != nil {
				return false, err
			}
		}
		return false, contract.Fail("evidence_stale", p.StaleReason)
	}
	if err := c.reviewedBase(ctx, r, target); err != nil {
		return false, err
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
	p.TargetSHA = target
	all := false
	if g.SkipCI {
		p.Status = "skipped"
		p.Outcome = "disabled"
		p.ObservedAt = contract.Now()
		p.Jobs = nil
		p.PipelineID = 0
		p.PipelineSHA = ""
		all = true
	} else if g.GitHub != nil {
		if err := c.actions(ctx, r, p); err != nil {
			return false, err
		}
		all = p.Outcome == "passed"
		if !all && !r.RefreshOnly {
			if _, err = wait(); err != nil {
				return false, err
			}
			if p.Outcome == "code_failure" {
				return false, c.githubFailure(ctx, r, p)
			}
			if p.Outcome != "pending" {
				return false, contract.Fail("ci_"+p.Outcome, "GitHub Actions: "+p.Outcome)
			}
			return false, nil
		}
	} else {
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
		all = v.outcome == "passed"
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
			if mr.MergeStatus == "conflict" {
				return false, contract.Fail("evidence_stale", "merge conflict")
			}
			if !canWrite {
				return false, c.save(ctx, r.ID, p)
			}
			// The graph and requirements reads can outlast a review.
			if err := c.CheckFeedback(ctx, r); err != nil {
				return false, err
			}
			// Persist the intent across polling, cancellation and restart.
			p.ReadyPending = true
			if err = c.save(ctx, r.ID, p); err != nil {
				return false, err
			}
			if err = c.backend(g).draft(ctx, g, mr, false); err != nil {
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
	username := "oauth2"
	if g.GitHub != nil {
		username = "x-access-token"
	}
	if err := process.Atomic(askpass, []byte("#!/bin/sh\ncase \"$1\" in *Username*) printf '%s' "+username+" ;; *) printf '%s' \"$REVIEWLOOP_GIT_TOKEN\" ;; esac\n"), 0700); err != nil {
		return nil, err
	}
	env := process.Env(map[string]string{"GIT_ASKPASS": askpass, "GIT_TERMINAL_PROMPT": "0", "REVIEWLOOP_GIT_TOKEN": os.Getenv(g.AuthEnv), "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"})
	return env, nil
}

// CheckDraftCI is the read-only preflight for the whole release set.
func (c *Client) CheckDraftCI(ctx context.Context, r contract.Run) error {
	p := r.Publication
	if p == nil || p.Outcome != "passed" || p.CandidateSHA != r.CandidateSHA || r.Profile.GitLab == nil || r.Profile.GitLab.SkipCI {
		return contract.Fail("evidence_stale", "workspace requires verified GitLab CI")
	}
	if err := c.confirmCI(ctx, r, p, true); err != nil {
		return err
	}
	mr, err := c.recheckRefs(ctx, r)
	if err != nil {
		return err
	}
	if !mr.Draft {
		return contract.Fail("evidence_stale", "workspace MR must still be Draft")
	}
	return nil
}
