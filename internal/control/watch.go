package control

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"reviewloop/internal/contract"
)

// Reuse the manual action's identity, allowlist, revision and SHA checks.
// Polling does not occupy a worker and never approves or resolves a thread.
func (s *Service) watchFeedback() {
	next := map[string]time.Time{}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-ticker.C:
			if err := s.pollFeedback(s.ctx, now, next); err != nil && s.ctx.Err() == nil {
				log.Printf("feedback scan failed: %v", err)
			}
		}
	}
}

func (s *Service) pollFeedback(ctx context.Context, now time.Time, next map[string]time.Time) error {
	rows, err := s.Store.DB.QueryContext(ctx, `SELECT r.data,COALESCE(d.revision,0) FROM runs r LEFT JOIN delivery_scans d ON d.run_id=r.id AND d.failures<3 LEFT JOIN batches b ON b.id=json_extract(CAST(r.data AS TEXT),'$.batch_id')
 WHERE json_extract(CAST(r.data AS TEXT),'$.status')='delivered'
 AND (d.run_id IS NOT NULL OR coalesce(json_extract(CAST(r.data AS TEXT),'$.profile.gitlab.watch_seconds'),json_extract(CAST(r.data AS TEXT),'$.profile.github.watch_seconds'))>0)
 AND COALESCE(json_extract(CAST(b.data AS TEXT),'$.paused'),0)=0`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type scan struct {
		contract.Run
		delivery int64
	}
	var due []scan
	for rows.Next() {
		var data []byte
		var r scan
		if err := rows.Scan(&data, &r.delivery); err != nil {
			return err
		}
		if err := json.Unmarshal(data, &r.Run); err != nil {
			return err
		}
		if r.delivery > 0 || !now.Before(next[r.ID]) {
			due = append(due, r)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, r := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if interval := r.Profile.Forge().WatchSeconds; interval > 0 {
			next[r.ID] = now.Add(time.Duration(interval) * time.Second)
		}
		poll, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := s.action(poll, r.ID, contract.Action{OperationID: contract.ID(), Action: "feedback", ExpectedRevision: r.Revision}, true)
		cancel()
		var failure *contract.Error
		empty := errors.As(err, &failure) && failure.Code == "no_feedback"
		if err != nil && !empty {
			log.Printf("feedback read for run %s failed (%T)", r.ID, err)
			// A permanently closed MR must not turn a single readback
			// into continuous polling when watch_seconds is disabled.
			if r.delivery > 0 && ctx.Err() == nil {
				if _, err = s.Store.DB.ExecContext(ctx, "UPDATE delivery_scans SET failures=failures+1 WHERE run_id=? AND revision=?", r.ID, r.delivery); err != nil {
					return err
				}
			}
			continue
		}
		if r.delivery > 0 && !(empty && failure.Retryable) {
			if _, err = s.Store.DB.ExecContext(ctx, "DELETE FROM delivery_scans WHERE run_id=? AND revision=?", r.ID, r.delivery); err != nil {
				return err
			}
		}
	}
	return nil
}
