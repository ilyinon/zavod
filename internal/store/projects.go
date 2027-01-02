package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"reviewloop/internal/contract"
)

func (s *Store) Projects(ctx context.Context) ([]contract.ProjectSummary, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT p.summary,(SELECT count(*) FROM project_tasks t WHERE t.project_id=p.id) FROM projects p ORDER BY p.rowid DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.ProjectSummary{}
	for rows.Next() {
		var p contract.ProjectSummary
		var raw []byte
		var count int
		if err = rows.Scan(&raw, &count); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		p.TaskCount = count
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) Project(ctx context.Context, id string) (contract.Project, error) {
	var p contract.Project
	var data []byte
	err := s.DB.QueryRowContext(ctx, "SELECT data FROM projects WHERE id=?", id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return p, contract.Fail("not_found", "Проект не найден.")
	}
	if err != nil {
		return p, err
	}
	err = json.Unmarshal(data, &p)
	return p, err
}

func (s *Store) SaveProject(ctx context.Context, p contract.Project) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	summary, err := json.Marshal(p.Summary())
	if err != nil {
		return err
	}
	return s.saveDraft(ctx, p.ID, "", data, summary)
}

func (s *Store) SaveTask(ctx context.Context, projectID string, t contract.TaskInput) error {
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return s.saveDraft(ctx, projectID, t.ID, data, nil)
}

func (s *Store) saveDraft(ctx context.Context, projectID, taskID string, data, summary []byte) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var result sql.Result
	kind := "project.created"
	if taskID == "" {
		result, err = tx.ExecContext(ctx, "INSERT INTO projects(id,summary,data) VALUES(?,?,?) ON CONFLICT(id) DO NOTHING", projectID, summary, data)
	} else {
		kind = "project.task_created"
		result, err = tx.ExecContext(ctx, "INSERT INTO project_tasks(id,project_id,operation_id,data) VALUES(?,?,?,?) ON CONFLICT(id) DO NOTHING", taskID, projectID, contract.ID(), data)
	}
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		// Only acknowledge retries of the same immutable payload.
		var same bool
		if taskID == "" {
			err = tx.QueryRowContext(ctx, "SELECT data=? FROM projects WHERE id=?", data, projectID).Scan(&same)
		} else {
			err = tx.QueryRowContext(ctx, "SELECT data=? AND project_id=? FROM project_tasks WHERE id=?", data, projectID, taskID).Scan(&same)
		}
		if err != nil {
			return err
		}
		if !same {
			return contract.Fail("revision_conflict", "Этот ID уже используется.")
		}
		return nil
	}
	if err = event(ctx, tx, "project:"+projectID, 1, kind, nil); err != nil {
		return err
	}
	return s.Fault.Do("db.project", tx.Commit)
}

func (s *Store) Task(ctx context.Context, projectID, taskID string) (contract.TaskInput, string, error) {
	var t contract.TaskInput
	var op string
	var data []byte
	err := s.DB.QueryRowContext(ctx, "SELECT data,operation_id FROM project_tasks WHERE project_id=? AND id=?", projectID, taskID).Scan(&data, &op)
	if errors.Is(err, sql.ErrNoRows) {
		return t, "", contract.Fail("not_found", "В проекте нет такой задачи.")
	}
	if err != nil {
		return t, "", err
	}
	err = json.Unmarshal(data, &t)
	return t, op, err
}

// The run or workspace and its receipt commit together. Joining the receipt
// keeps drafts consistent even after a lost response or a controller restart.
func projectScope(ctx context.Context, tx *sql.Tx, id string, out *contract.Snapshot) (map[string][]string, error) {
	archived := id == "archive"
	if !archived {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM projects WHERE id=?)", id).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			return nil, contract.Fail("not_found", "Проект не найден.")
		}
	}
	query := `SELECT t.data,
  coalesce(json_extract(CAST(c.response AS TEXT),'$.run_id'),''),
  coalesce(b.id,''),coalesce(json_extract(CAST(b.data AS TEXT),'$.run_ids'),'[]')
 FROM project_tasks t LEFT JOIN controls c ON t.operation_id=c.id
 LEFT JOIN batches b ON b.id=json_extract(CAST(c.response AS TEXT),'$.batch_id')`
	var args []any
	if !archived {
		query += " WHERE t.project_id=?"
		args = append(args, id)
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY t.rowid DESC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := map[string][]string{"runs": {}, "batches": {}}
	for rows.Next() {
		var raw, members []byte
		var t contract.ProjectTask
		if err = rows.Scan(&raw, &t.RunID, &t.BatchID, &members); err != nil {
			return nil, err
		}
		if !archived {
			if err = json.Unmarshal(raw, &t.TaskInput); err != nil {
				return nil, err
			}
			out.Tasks = append(out.Tasks, t)
		}
		if t.RunID != "" {
			ids["runs"] = append(ids["runs"], t.RunID)
		}
		if t.BatchID != "" {
			var children []string
			if err = json.Unmarshal(members, &children); err != nil {
				return nil, err
			}
			ids["batches"] = append(ids["batches"], t.BatchID)
			ids["runs"] = append(ids["runs"], children...)
		}
	}
	return ids, rows.Err()
}
