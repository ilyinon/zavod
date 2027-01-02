package store

import (
	"context"
	"encoding/json"

	"reviewloop/internal/contract"
)

type QueueItem struct {
	Run         contract.Run
	Parallelism int
	Paused      bool
}

// Queue reads a single FIFO snapshot. The expression index works on
// existing databases without duplicating status in a second column.
func (s *Store) Queue(ctx context.Context) ([]QueueItem, error) {
	rows, err := s.DB.QueryContext(ctx, `
 SELECT r.data, COALESCE(json_extract(CAST(b.data AS TEXT),'$.parallelism'),0), COALESCE(json_extract(CAST(b.data AS TEXT),'$.paused'),0)
 FROM runs AS r
 LEFT JOIN batches AS b ON b.id=json_extract(CAST(r.data AS TEXT),'$.batch_id')
 WHERE json_extract(CAST(r.data AS TEXT),'$.status')='queued'
 AND COALESCE(json_extract(CAST(b.data AS TEXT),'$.workspace.status'),'') NOT IN ('reopening','releasing')
 AND (COALESCE(json_extract(CAST(b.data AS TEXT),'$.paused'),0)=0 OR json_extract(CAST(r.data AS TEXT),'$.next_poll_at_ms')>0)
 ORDER BY r.rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []QueueItem
	for rows.Next() {
		var data []byte
		var item QueueItem
		if err = rows.Scan(&data, &item.Parallelism, &item.Paused); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(data, &item.Run); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
