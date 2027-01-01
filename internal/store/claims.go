package store

import (
	"context"
	"database/sql"
	"errors"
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

func checkClaim(ctx context.Context, q queryRow, c Claim) error {
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM issue_claims i JOIN runs r ON r.id=i.run_id WHERE i.source_id=? AND i.issue_id=? AND (i.generation>=? OR json_extract(CAST(r.data AS TEXT),'$.status') NOT IN ('cancelled','delivered','verified_local','already_fixed')))`, c.Source, c.Issue, c.Generation).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrClaimed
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
