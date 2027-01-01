package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"reviewloop/internal/contract"
)

type AgentMetrics struct {
	contract.Usage
	Attempts     int      `json:"attempts"`
	Failed       int      `json:"failed"`
	UnknownUsage int      `json:"unknown_usage_attempts"`
	Cost         *float64 `json:"estimated_usd"`
	Confirmed    int      `json:"confirmed"`
	Minor        int      `json:"minor"`
	Disproved    int      `json:"disproved"`
	Unique       int      `json:"unique_confirmed"`
}
type RunMetrics struct {
	AutonomousComplete bool                     `json:"autonomous_complete"`
	FirstPass          bool                     `json:"first_pass"`
	Reopened           int                      `json:"reopened"`
	NoProgress         int                      `json:"no_progress"`
	Interventions      int                      `json:"interventions"`
	Clock              contract.Clock           `json:"clock"`
	ElapsedMS          *int64                   `json:"time_to_verified_ms,omitempty"`
	Diff               *contract.DiffStats      `json:"diff,omitempty"`
	PlanRounds         int                      `json:"plan_rounds"`
	CodeRounds         int                      `json:"code_rounds"`
	Total              AgentMetrics             `json:"total"`
	Roles              map[string]*AgentMetrics `json:"roles"`
}

func recordOutcomes(ctx context.Context, tx *sql.Tx, r contract.Run) error {
	verdicts := make(map[string]string, len(r.Decisions))
	for _, d := range r.Decisions {
		verdicts[d.FindingID] = d.Verdict
	}
	for _, f := range r.Findings {
		fp := contract.Digest([]string{strings.TrimSpace(f.Location), strings.ToLower(strings.Join(strings.Fields(f.Title), " ")), strings.Join(strings.Fields(f.Scenario), " ")})
		_, err := tx.ExecContext(ctx, `INSERT INTO review_outcomes(run_id,finding_id,reviewer,fingerprint,verdict)
  VALUES(?,?,?,?,?) ON CONFLICT(run_id,finding_id) DO NOTHING`, r.ID, f.ID, f.Reviewer, fp, verdicts[f.ID])
		if err != nil {
			return err
		}
	}
	return nil
}

func (a *AgentMetrics) add(j contract.Job, price *contract.Pricing) {
	a.Attempts++
	if j.Status == "failed" || j.Status == "interrupted" {
		a.Failed++
	}
	u := j.Usage
	if u != nil {
		a.Turns += u.Turns
		a.Missing += u.Missing
		a.Input += u.Input
		a.Cached += u.Cached
		a.Output += u.Output
	}
	if u == nil || u.Turns == 0 || u.Missing != 0 {
		a.UnknownUsage++
		a.Cost = nil
		return
	}
	if price == nil || price.Input == nil || price.Output == nil || (a.Attempts > 1 && a.Cost == nil) {
		a.Cost = nil
		return
	}
	cached := price.Cached
	if cached == nil {
		cached = price.Input
	}
	if a.Cost == nil {
		a.Cost = new(float64)
	}
	*a.Cost += (float64(u.Input-u.Cached)*(*price.Input) + float64(u.Cached)*(*cached) + float64(u.Output)*(*price.Output)) / 1e6
}

func (s *Store) Metrics(ctx context.Context, id string) (RunMetrics, error) {
	out := RunMetrics{Roles: map[string]*AgentMetrics{}}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	r, err := readRun(ctx, tx, id)
	if err != nil {
		return out, err
	}
	out.PlanRounds = r.Budgets["plan_rounds"].Consumed
	out.CodeRounds = r.Budgets["code_rounds"].Consumed
	out.Clock = r.Clock.At(time.Now().UnixMilli())
	out.NoProgress = r.NoProgress
	out.Interventions = r.Interventions
	done := r.Status == "verified_local" || r.Status == "already_fixed" || r.Status == "delivered"
	out.AutonomousComplete = done && r.Interventions == 0
	out.FirstPass = done && out.CodeRounds == 1 && out.PlanRounds <= 1 && r.Budgets["check_cycles"].Consumed == 1
	if start, err := time.Parse(time.RFC3339Nano, r.CreatedAt); err == nil && done {
		if end, err := time.Parse(time.RFC3339Nano, r.VerifiedAt); err == nil {
			elapsed := end.Sub(start).Milliseconds()
			out.ElapsedMS = &elapsed
		}
	}
	out.Reopened = r.Reopened
	if r.DiffStats != nil && r.DiffStats.SHA == r.CandidateSHA {
		out.Diff = r.DiffStats
	}
	// Read attempts, not the final job snapshot. A reused result has no new attempt.
	rows, err := tx.QueryContext(ctx, `SELECT a.data FROM jobs j JOIN attempts a ON a.job_id=j.id
 WHERE j.run_id=? AND a.status IN ('succeeded','failed','interrupted')`, id)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err = rows.Scan(&data); err != nil {
			return out, err
		}
		var j contract.Job
		if err = json.Unmarshal(data, &j); err != nil {
			return out, err
		}
		if out.Roles[j.Role] == nil {
			out.Roles[j.Role] = &AgentMetrics{}
		}
		price := r.Profile.Models[j.Role].Pricing
		if j.UsedModel != nil {
			price = j.UsedModel.Pricing
		}
		out.Roles[j.Role].add(j, price)
		out.Total.add(j, price)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	scores, err := tx.QueryContext(ctx, `SELECT reviewer, sum(verdict='confirmed'),sum(verdict='minor'),sum(verdict='disproved'),
 COUNT(DISTINCT CASE WHEN verdict='confirmed' THEN fingerprint END)
 FROM review_outcomes WHERE run_id=? GROUP BY reviewer`, id)
	if err != nil {
		return out, err
	}
	defer scores.Close()
	for scores.Next() {
		var role string
		var confirmed, minor, disproved, unique int
		if err = scores.Scan(&role, &confirmed, &minor, &disproved, &unique); err != nil {
			return out, err
		}
		if out.Roles[role] == nil {
			out.Roles[role] = &AgentMetrics{}
		}
		a := out.Roles[role]
		a.Confirmed, a.Minor, a.Disproved, a.Unique = confirmed, minor, disproved, unique
		out.Total.Confirmed += confirmed
		out.Total.Minor += minor
		out.Total.Disproved += disproved
	}
	if err = scores.Err(); err != nil {
		return out, err
	}
	err = tx.QueryRowContext(ctx, `SELECT count(DISTINCT fingerprint) FROM review_outcomes WHERE run_id=? AND verdict='confirmed'`, id).Scan(&out.Total.Unique)
	if err != nil {
		return out, err
	}
	return out, s.Fault.Do("db.metrics", tx.Commit)
}
