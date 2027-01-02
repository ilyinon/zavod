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
	rows, err := s.Store.DB.QueryContext(ctx, `SELECT r.data FROM runs r LEFT JOIN batches b ON b.id=json_extract(CAST(r.data AS TEXT),'$.batch_id')
 WHERE json_extract(CAST(r.data AS TEXT),'$.status')='delivered'
 AND coalesce(json_extract(CAST(r.data AS TEXT),'$.profile.gitlab.watch_seconds'),json_extract(CAST(r.data AS TEXT),'$.profile.github.watch_seconds'))>0
 AND COALESCE(json_extract(CAST(b.data AS TEXT),'$.paused'),0)=0`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var due []contract.Run
	for rows.Next() {
		var data []byte
		var r contract.Run
		if err := rows.Scan(&data); err != nil {
			return err
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return err
		}
		if !now.Before(next[r.ID]) {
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
		next[r.ID] = now.Add(time.Duration(r.Profile.Forge().WatchSeconds) * time.Second)
		poll, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := s.action(poll, r.ID, contract.Action{OperationID: contract.ID(), Action: "feedback", ExpectedRevision: r.Revision}, true)
		cancel()
		if err != nil {
			var failure *contract.Error
			if errors.As(err, &failure) && failure.Code == "no_feedback" {
				continue
			}
			log.Printf("feedback read for run %s failed (%T)", r.ID, err)
		}
	}
	return nil
}
