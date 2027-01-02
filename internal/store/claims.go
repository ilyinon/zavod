package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"reviewloop/internal/contract"
)

var ErrClaimed = errors.New("issue already claimed")
var ErrCapacity = errors.New("intake limit reached")

type Claim struct {
	Source, Issue             string
	Generation, Daily, Queued int
}
type queryRow interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Share admission across manual, batch and scheduled runs, including
// those created before the scheduler was enabled. Only the scheduler
// consumes daily capacity and records explicit requeue generations.
func checkIssue(ctx context.Context, q queryRow, source, issue, exclude, group string, includeCompleted bool) error {
	var exists bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runs
 WHERE rtrim(json_extract(CAST(data AS TEXT),'$.profile.sources.jira.url'),'/')=?
 AND json_extract(CAST(data AS TEXT),'$.documents[0].id')=? AND id<>? AND (?='' OR coalesce(json_extract(CAST(data AS TEXT),'$.batch_id'),'')<>?)
 AND json_extract(CAST(data AS TEXT),'$.status') NOT IN ('cancelled','failed')
 AND (? OR json_extract(CAST(data AS TEXT),'$.status') NOT IN ('delivered','verified_local','already_fixed')))`,
		strings.TrimRight(source, "/"), issue, exclude, group, group, includeCompleted).Scan(&exists)
	if err != nil {
		return err
	}
	if exists {
		return ErrClaimed
	}
	return nil
}

func checkRunIssue(ctx context.Context, q queryRow, r *contract.Run) error {
	if r.Profile.Sources == nil || len(r.Documents) == 0 || r.Documents[0].ID == "" {
		return nil
	}
	group := ""
	if r.Member != nil {
		group = r.BatchID
	}
	return checkIssue(ctx, q, r.Profile.Sources.Jira.URL, r.Documents[0].ID, r.ID, group, false)
}

func checkClaim(ctx context.Context, q queryRow, c Claim) error {
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM issue_claims i JOIN runs r ON r.id=i.run_id WHERE i.source_id=? AND i.issue_id=? AND (i.generation>=? OR json_extract(CAST(r.data AS TEXT),'$.status') NOT IN ('cancelled','delivered','verified_local','already_fixed')))`, c.Source, c.Issue, c.Generation).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrClaimed
	}
	if err := checkIssue(ctx, q, c.Source, c.Issue, "", "", c.Generation == 0); err != nil {
		return err
	}
	var daily, queued int
	if err := q.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM issue_claims WHERE day=date('now')), (SELECT count(*) FROM runs WHERE json_extract(CAST(data AS TEXT),'$.status')='queued' AND json_extract(CAST(data AS TEXT),'$.scheduled')=1)`).Scan(&daily, &queued); err != nil {
		return err
	}
	if daily >= c.Daily || queued >= c.Queued {
		return ErrCapacity
	}
	return nil
}
func (s *Store) CheckClaim(ctx context.Context, c Claim) error { return checkClaim(ctx, s.DB, c) }

// Intake failures defer only this issue and route. They consume no claim
// or daily quota. Persist reason codes only, never remote error bodies.
func (s *Store) IntakeDeferred(ctx context.Context, route, id string) (bool, error) {
	var deferred bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM intake_failures WHERE route=? AND issue_id=? AND retry_at>unixepoch())`, route, id).Scan(&deferred)
	return deferred, err
}

func (s *Store) DeferIntake(ctx context.Context, route, id, reason string, seconds int) error {
	err := s.exec(ctx, "db.deferIntake", `INSERT INTO intake_failures(route,issue_id,reason,retry_at) VALUES(?,?,?,unixepoch()+?)
    ON CONFLICT(route,issue_id) DO UPDATE SET reason=excluded.reason,retry_at=excluded.retry_at`, route, id, reason, seconds)
	return err
}

func (s *Store) ClearIntakeFailure(ctx context.Context, route, id string) error {
	err := s.exec(ctx, "db.clearIntake", "DELETE FROM intake_failures WHERE route=? AND issue_id=?", route, id)
	return err
}
