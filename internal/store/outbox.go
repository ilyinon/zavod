package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"time"

	"reviewloop/internal/contract"
)

type JiraEvent struct {
	ID               int64
	RunID, Kind, Ref string
	Posted           bool
	Attempts         int
}

func enqueueJira(ctx context.Context, tx *sql.Tx, r contract.Run) error {
	if r.JiraRoute == "" || !r.Publish || len(r.Documents) == 0 {
		return nil
	}
	add := func(kind, ref string) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO jira_outbox(run_id,kind,ref) VALUES(?,?,?) ON CONFLICT(run_id,kind,ref)
 DO UPDATE SET state='pending',detail='',next_at=0
 WHERE excluded.kind IN ('review','done') AND state='skipped' AND detail='superseded'`, r.ID, kind, ref)
		return err
	}
	if r.Status == "running" && r.Phase == "implement" && (!r.Profile.HumanValidatePlan || r.Gates["human_plan"].Target == r.PlanVersion) && (!r.Bugfix || r.RegressionProof != "") {
		if err := add("progress", "start"); err != nil {
			return err
		}
	}
	if r.Status == "attention_required" && r.Stop != nil && r.Stop.Category == "clarification_required" {
		return add("clarify", r.InputVersion)
	}
	p := r.Publication
	if p == nil || p.MRIID < 1 || p.MRURL == "" {
		return nil
	}
	if err := add("link", strconv.Itoa(p.MRIID)); err != nil {
		return err
	}
	if r.Status == "delivered" && p.Ready && p.CandidateSHA == r.CandidateSHA && r.Gates["publication"].SHA == r.CandidateSHA {
		if err := add("review", r.CandidateSHA); err != nil {
			return err
		}
		return add("done", r.CandidateSHA)
	}
	return nil
}

// One local worker per controller. A lease recovers work after a crash.
// Each mutation records intent before HTTP, so a retry starts with readback.
func (s *Store) NextJira(ctx context.Context) (JiraEvent, error) {
	var e JiraEvent
	err := s.DB.QueryRowContext(ctx, `UPDATE jira_outbox SET next_at=unixepoch()+120 WHERE id=(
 SELECT a.id FROM jira_outbox a WHERE a.state='pending' AND a.next_at<=unixepoch()
 AND NOT EXISTS(SELECT 1 FROM jira_outbox b WHERE b.run_id=a.run_id AND b.id<a.id AND b.state='pending' AND b.kind IN ('progress','review') AND a.kind IN ('review','done'))
 ORDER BY a.next_at,a.id LIMIT 1)
 RETURNING id,run_id,kind,ref,posted,attempts`).Scan(&e.ID, &e.RunID, &e.Kind, &e.Ref, &e.Posted, &e.Attempts)
	return e, err
}
func (s *Store) PostingJira(ctx context.Context, e JiraEvent, posted bool) error {
	res, err := s.DB.ExecContext(ctx, "UPDATE jira_outbox SET posted=? WHERE id=? AND state='pending'", posted, e.ID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return fmt.Errorf("missing Jira operation")
	}
	return nil
}
func (s *Store) FinishJira(ctx context.Context, e JiraEvent, state, detail string, delay time.Duration) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE jira_outbox SET state=?,detail=?,attempts=?,next_at=? WHERE id=?`, state, detail, e.Attempts, time.Now().Add(delay).Unix(), e.ID)
	return err
}

type JiraStatus struct {
	Kind     string `json:"kind"`
	State    string `json:"state"`
	Detail   string `json:"detail"`
	Failures int    `json:"failures"`
	Next     int64  `json:"next_unix"`
}

func (s *Store) JiraStatus(ctx context.Context, id string) ([]JiraStatus, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT kind,state,detail,attempts,next_at FROM jira_outbox WHERE run_id=? ORDER BY id", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []JiraStatus{}
	for rows.Next() {
		var v JiraStatus
		if err = rows.Scan(&v.Kind, &v.State, &v.Detail, &v.Failures, &v.Next); err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}
