package publication

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"reviewloop/internal/contract"
	"reviewloop/internal/process"
	"reviewloop/internal/workspace"
)

// Fetch an observed target without changing the checked-out branch.
func (c *Client) SyncTarget(ctx context.Context, r contract.Run) (string, error) {
	g := r.Profile.GitLab
	sha, err := c.branch(ctx, g, g.TargetBranch)
	if err != nil {
		return "", err
	}
	if sha == r.BaseSHA {
		return "", nil
	}
	if !regexp.MustCompile("^[a-f0-9]{40}([a-f0-9]{24})?$").MatchString(sha) {
		return "", fmt.Errorf("invalid GitLab target SHA")
	}
	dir := c.Store.RunDir(r.ID)
	work := filepath.Join(dir, "work")
	if _, err := workspace.Git(ctx, work, "cat-file", "-e", sha+"^{commit}"); err == nil {
		return sha, nil
	}
	var project struct {
		ID  int    `json:"id"`
		URL string `json:"http_url_to_repo"`
	}
	if err := c.request(ctx, g, "GET", projectPath(g), nil, &project); err != nil {
		return "", err
	}
	if project.ID != g.ProjectID || !sameOrigin(project.URL, g.BaseURL) {
		return "", fmt.Errorf("GitLab project mismatch")
	}
	env, err := gitEnvironment(dir, g)
	if err != nil {
		return "", err
	}
	_, err = process.Execute(ctx, filepath.Join(dir, "execution"), process.Request{ID: contract.ID(), Dir: work, Env: env, Timeout: 2 * time.Minute, Redactions: []string{os.Getenv(g.AuthEnv)}, Argv: []string{"git", "-c", "core.hooksPath=/dev/null", "-c", "credential.helper=", "-c", "http.followRedirects=false", "fetch", "--no-tags", "--no-recurse-submodules", "--", project.URL, "refs/heads/" + g.TargetBranch}})
	if err != nil {
		return "", err
	}
	got, err := workspace.Git(ctx, work, "rev-parse", "FETCH_HEAD")
	if err != nil || got != sha {
		return "", contract.Fail("evidence_stale", "target changed while fetching")
	}
	return sha, nil
}
