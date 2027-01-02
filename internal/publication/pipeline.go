package publication

import (
	"cmp"
	"context"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"reflect"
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
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Downstream *struct {
		ID        int `json:"id"`
		ProjectID int `json:"project_id"`
	} `json:"downstream_pipeline"`
}

// A Link can advertise another page even if the instance omits X-Next-Page.
// Validate its page number, but never send credentials to a supplied URL.
func nextLink(h http.Header, page int) (bool, error) {
	next := false
	for _, line := range h.Values("Link") {
		for line != "" {
			target, tail, ok := strings.Cut(strings.TrimSpace(line), ">")
			if !ok || !strings.HasPrefix(target, "<") {
				return false, fmt.Errorf("invalid Link")
			}
			params, rest, _ := strings.Cut(tail, ",")
			line = rest
			_, values, err := mime.ParseMediaType("link" + params)
			if err != nil {
				return false, err
			}
			if !slices.Contains(strings.Fields(values["rel"]), "next") {
				continue
			}
			u, err := url.Parse(target[1:])
			if err != nil || next || u.Query().Get("page") != strconv.Itoa(page+1) {
				return false, fmt.Errorf("invalid next page")
			}
			next = true
		}
	}
	return next, nil
}

type pageInfo struct {
	total, pages, limit int
	promised            bool
}

func (p *pageInfo) more(h http.Header, page, size, count int) (bool, error) {
	bad := contract.Fail("ci_transient", "inconsistent GitLab pagination")
	if raw := h.Get("X-Page"); raw != "" && raw != strconv.Itoa(page) {
		return false, bad
	}
	for key, dst := range map[string]*int{"X-Total": &p.total, "X-Total-Pages": &p.pages, "X-Per-Page": &p.limit} {
		if raw := h.Get(key); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 || *dst >= 0 && *dst != n {
				return false, bad
			}
			*dst = n
		}
	}
	if p.limit == 0 || p.limit > 0 && size > p.limit || p.total >= 0 && count > p.total {
		return false, bad
	}
	if p.pages >= 0 && page > p.pages && !(page == 1 && size == 0) {
		return false, bad
	}
	link, err := nextLink(h, page)
	if err != nil {
		return false, bad
	}
	next := h.Get("X-Next-Page")
	if next != "" && next != strconv.Itoa(page+1) {
		return false, bad
	}
	more := link || next != "" || p.total > count || p.pages > page
	last := p.total == count || p.pages >= 0 && p.pages <= page || next == "" && h.Values("X-Next-Page") != nil
	// An explicit next page must contain records. Only a speculative
	// probe after a full page may legitimately return an empty array.
	if more && (last || size == 0) || size == 0 && (p.promised || page > 1 && p.pages >= page) {
		return false, bad
	}
	p.promised = link || next != ""
	if more || last {
		return more, nil
	}
	return size == 100 || size == p.limit, nil
}

// Reject shifting page boundaries even when the total count is unchanged.
func recordID(item any) any {
	switch v := item.(type) {
	case pipelineJob:
		return v.ID
	case Pipeline:
		return v.ID
	case bridge:
		if v.ID > 0 {
			return v.ID
		}
	case discussion:
		if v.ID != "" {
			return v.ID
		}
	}
	return nil
}

func pages[T any](ctx context.Context, c *Client, g *contract.GitLab, path string) ([]T, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	var all []T
	info := pageInfo{total: -1, pages: -1, limit: -1}
	seen := map[any]bool{}
	for page := 1; page <= 100; page++ {
		var part []T
		var h http.Header
		if err := c.requestHeaders(ctx, g, "GET", fmt.Sprintf("%s%sper_page=100&page=%d", path, sep, page), nil, &part, &h); err != nil {
			return nil, err
		}
		if part == nil || len(part) > 100 {
			return nil, fmt.Errorf("invalid GitLab page")
		}
		for _, item := range part {
			if id := recordID(item); id != nil {
				if seen[id] {
					return nil, contract.Fail("ci_transient", "repeated GitLab record")
				}
				seen[id] = true
			}
		}
		all = append(all, part...)
		more, err := info.more(h, page, len(part), len(all))
		if err != nil {
			return nil, err
		}
		if !more {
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
	g := r.Profile.Forge()
	if err := r.Profile.Validate(true); err != nil {
		return err
	}
	if g.SkipCI || g.GitHub != nil {
		return contract.Fail("insufficient_evidence", "already_fixed requires verified GitLab target CI")
	}
	target, err := c.branch(ctx, g, g.TargetBranch)
	if err != nil {
		return err
	}
	if target != r.CandidateSHA {
		return contract.Fail("evidence_stale", "already_fixed: текущий target отличается от проверенного candidate")
	}

	latest, err := c.latestPipeline(ctx, r, 0, target)
	if err != nil {
		return err
	}
	if latest == nil {
		return fmt.Errorf("already_fixed: отсутствует pipeline точного target SHA")
	}
	pipeline, err := c.pipelineDetail(ctx, r, *latest, true)
	if err != nil {
		return err
	}
	jobs, err := c.graph(ctx, g, pipeline)
	if err != nil {
		return err
	}
	v := selectJobs(g, pipeline, jobs)
	if v.outcome != "passed" {
		return fmt.Errorf("already_fixed: target CI и обязательные jobs ещё не подтверждены")
	}
	p := &contract.Publication{OperationID: contract.ID(), CandidateSHA: target, TargetSHA: target, PipelineID: pipeline.ID, PipelineSHA: pipeline.SHA, Status: "success", Jobs: v.states, Evidence: v.evidence, Outcome: v.outcome, Ready: true, ObservedAt: contract.Now()}
	if err = c.confirmCI(ctx, r, p, false); err != nil {
		return err
	}
	if err = c.checkTarget(ctx, g, target); err != nil {
		return err
	}
	return c.save(ctx, r.ID, p)
}

// Use identical selection rules for the first observation and every
// confirmation. A target-only delivery has no MR.
func (c *Client) latestPipeline(ctx context.Context, r contract.Run, iid int, target string) (*Pipeline, error) {
	g := r.Profile.Forge()
	path := projectPath(g) + "/merge_requests/" + strconv.Itoa(iid) + "/pipelines"
	if iid == 0 {
		path = projectPath(g) + "/pipelines?sha=" + url.QueryEscape(target) + "&ref=" + url.QueryEscape(g.TargetBranch)
	}
	pipelines, err := pages[Pipeline](ctx, c, g, path)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(pipelines, newestFirst)

	for i := range pipelines {
		pipeline := &pipelines[i]
		if iid == 0 {
			if pipeline.SHA == target && pipeline.Ref == g.TargetBranch {
				return pipeline, nil
			}
			continue
		}
		if g.PipelineKind == "branch" && pipeline.SHA == r.CandidateSHA && pipeline.Ref == r.Branch {
			return pipeline, nil
		}
		if g.PipelineKind == "merged_result" && pipeline.Source == "merge_request_event" {
			var commit struct {
				Parents []string `json:"parent_ids"`
			}
			if err = c.request(ctx, g, "GET", projectPath(g)+"/repository/commits/"+url.PathEscape(pipeline.SHA), nil, &commit); err != nil {
				return nil, err
			}
			if len(commit.Parents) == 2 && ((commit.Parents[0] == target && commit.Parents[1] == r.CandidateSHA) || (commit.Parents[1] == target && commit.Parents[0] == r.CandidateSHA)) {
				return pipeline, nil
			}
		}
	}

	return nil, nil
}

func (c *Client) pipelineDetail(ctx context.Context, r contract.Run, expected Pipeline, targetOnly bool) (Pipeline, error) {
	g := r.Profile.Forge()
	var actual Pipeline
	if err := c.request(ctx, g, "GET", projectPath(g)+"/pipelines/"+strconv.Itoa(expected.ID), nil, &actual); err != nil {
		return actual, err
	}
	valid := actual.ID > 0 && actual.ID == expected.ID && actual.SHA == expected.SHA
	switch {
	case targetOnly:
		valid = valid && actual.Ref == g.TargetBranch
	case g.PipelineKind == "branch":
		valid = valid && actual.Ref == r.Branch
	default:
		valid = valid && actual.Source == "merge_request_event"
	}
	if !valid {
		return actual, contract.Fail("evidence_stale", "Pipeline identity changed")
	}
	return actual, nil
}

func (c *Client) confirmJobs(ctx context.Context, g *contract.GitLab, p *contract.Publication) error {
	root := Pipeline{ID: p.PipelineID, Status: p.Status}
	jobs, err := c.graph(ctx, g, root)
	if err != nil {
		return err
	}
	v := selectJobs(g, root, jobs)
	if v.outcome != "passed" || !reflect.DeepEqual(v.evidence, p.Evidence) {
		return contract.Fail("evidence_stale", "Required CI jobs changed during verification")
	}
	return nil
}

func (c *Client) confirmCI(ctx context.Context, r contract.Run, p *contract.Publication, recheckJobs bool) error {
	g := r.Profile.Forge()
	if recheckJobs {
		if err := c.CheckFeedback(ctx, r); err != nil {
			return err
		}
	}
	if g.SkipCI || g.GitHub != nil {
		if recheckJobs && c.BeforeReady != nil {
			if err := c.BeforeReady(ctx, r); err != nil {
				return err
			}
		}
		if g.SkipCI {
			if p.Outcome != "disabled" {
				return contract.Fail("evidence_stale", "missing explicit skip")
			}
			return nil
		}
		copy := *p
		if err := c.actions(ctx, r, &copy); err != nil {
			return err
		}
		if copy.Outcome != "passed" || copy.PipelineID != p.PipelineID || contract.Digest(copy.Evidence) != contract.Digest(p.Evidence) {
			return contract.Fail("evidence_stale", "GitHub Actions changed")
		}
		return nil
	}
	if recheckJobs {
		if err := c.confirmJobs(ctx, g, p); err != nil {
			return err
		}
		// Check requirements after the potentially long job graph read.
		// The latest pipeline and Git refs are checked after this callback.
		if c.BeforeReady != nil {
			if err := c.BeforeReady(ctx, r); err != nil {
				return err
			}
		}
		if len(r.Documents) > 0 {
			// A downstream retry need not change the root pipeline. Re-read
			// job identities and bridge paths after the external source reads.
			if err := c.confirmJobs(ctx, g, p); err != nil {
				return err
			}
		}
	}
	latest, err := c.latestPipeline(ctx, r, p.MRIID, p.TargetSHA)
	if err != nil {
		return err
	}
	if latest == nil || latest.ID != p.PipelineID || latest.SHA != p.PipelineSHA {
		return contract.Fail("evidence_stale", "Latest matching pipeline changed during verification")
	}
	detail, err := c.pipelineDetail(ctx, r, *latest, p.MRIID == 0)
	if err != nil {
		return err
	}
	if detail.Status != "success" {
		return contract.Fail("evidence_stale", "Pipeline is no longer successful")
	}
	return nil
}
