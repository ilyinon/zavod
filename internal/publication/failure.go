package publication

import (
	"context"
	"fmt"
	"regexp"
	"reviewloop/internal/contract"
	"reviewloop/internal/process"
	"reviewloop/internal/workspace"
	"strings"
)

var errorLine = regexp.MustCompile(`(?im)^.*?(?:\bFAIL(?:ED)?\b|\bERROR\b|panic:|fatal:)`)

func excerpt(trace string) string {
	if len(trace) <= 64<<10 {
		return trace
	}
	const split = "\n[truncated]\n"
	head, tail := trace[:8<<10], trace[len(trace)-(32<<10):]
	middle := ""
	if m := errorLine.FindStringIndex(trace); m != nil {
		start := max(0, m[1]-4096)
		middle = trace[start:min(start+(23<<10), len(trace))] + split
	}
	return head + split + middle + tail
}
func (c *Client) failure(ctx context.Context, r contract.Run, jobs []contract.JobEvidence) error {
	secrets := workspace.Secrets(r.Profile)
	var out strings.Builder
	for _, job := range jobs[:min(len(jobs), 4)] {
		g := *r.Profile.GitLab
		g.ProjectID = job.ProjectID
		var trace []byte
		if err := c.request(ctx, &g, "GET", fmt.Sprintf("%s/jobs/%d/trace", projectPath(&g), job.JobID), nil, &trace); err != nil {
			return fmt.Errorf("CI trace unavailable: %w", err)
		}
		if len(trace) == 0 {
			return contract.Fail("ci_unknown", "empty CI trace")
		}
		fmt.Fprintf(&out, "Job %s (%d/%s) %s\n%s\n", job.Name, job.ProjectID, strings.Join(job.BridgePath, "/"), job.Reason, excerpt(process.Redact(string(trace), secrets)))
	}
	return c.recordFailure(ctx, r, process.Redact(out.String(), secrets), secrets)
}
func (c *Client) recordFailure(ctx context.Context, r contract.Run, summary string, secrets []string) error {
	artifact, err := c.Store.File(r.ID, "", "ci_failure", []byte(summary), secrets)
	if err != nil {
		return err
	}
	if err = c.Store.Register(ctx, artifact); err != nil {
		return err
	}
	return &contract.Error{Code: "ci_failed", Message: summary, Details: artifact.ID}
}
