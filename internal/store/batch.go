package store

import (
	"context"
	"encoding/json"

	"reviewloop/internal/contract"
)

func (s *Store) CreateBatch(ctx context.Context, b contract.Batch, runs []contract.Run, artifacts []contract.Artifact, operationID, digest string) (contract.Receipt, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contract.Receipt{}, err
	}
	defer tx.Rollback()
	old, err := previous(ctx, tx, operationID, digest)
	if err != nil {
		return contract.Receipt{}, err
	}
	if old != nil {
		return *old, nil
	}
	for i := range runs {
		if err = writeRun(ctx, tx, &runs[i], "run.created"); err != nil {
			return contract.Receipt{}, err
		}
	}
	for _, a := range artifacts {
		if err = register(ctx, tx, a); err != nil {
			return contract.Receipt{}, err
		}
	}
	data, _ := json.Marshal(b)
	if _, err = tx.ExecContext(ctx, "INSERT INTO batches(id,data) VALUES(?,?)", b.ID, data); err != nil {
		return contract.Receipt{}, err
	}
	if err = event(ctx, tx, b.ID, b.Revision, "batch.changed", b); err != nil {
		return contract.Receipt{}, err
	}
	result := contract.Receipt{OperationID: operationID, Accepted: true, BatchID: b.ID, Revision: b.Revision}
	if err = saveReceipt(ctx, tx, operationID, digest, result); err != nil {
		return result, err
	}
	return result, s.Fault.Do("db.createBatch", tx.Commit)
}
func (s *Store) ApplyBatch(ctx context.Context, id string, a contract.Action) (contract.Receipt, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contract.Receipt{}, err
	}
	defer tx.Rollback()
	digest := contract.Digest(struct {
		ID     string
		Action contract.Action
	}{id, a})
	old, err := previous(ctx, tx, a.OperationID, digest)
	if err != nil {
		return contract.Receipt{}, err
	}
	if old != nil {
		return *old, nil
	}
	var data []byte
	if err = tx.QueryRowContext(ctx, "SELECT data FROM batches WHERE id=?", id).Scan(&data); err != nil {
		return contract.Receipt{}, contract.Fail("not_found", "batch не найден")
	}
	var b contract.Batch
	if err = json.Unmarshal(data, &b); err != nil {
		return contract.Receipt{}, err
	}
	if b.Revision != a.ExpectedRevision {
		return contract.Receipt{}, contract.Fail("revision_conflict", "batch изменился")
	}
	if a.Action != "pause" && a.Action != "resume" {
		return contract.Receipt{}, contract.Fail("invalid_input", "неверное действие batch")
	}
	if b.Workspace != nil && a.Action == "resume" {
		if b.Workspace.Status == "cancelled" {
			return contract.Receipt{}, contract.Fail("invalid_transition", "resume a cancelled workspace through a component")
		}
		for _, id := range b.RunIDs {
			r, err := readRun(ctx, tx, id)
			if err != nil {
				return contract.Receipt{}, err
			}
			if r.Member != nil && r.Stop != nil && r.Stop.Category == "budget_exhausted" && (r.Status == "workspace_local" || r.Status == "workspace_ci") {
				return contract.Receipt{}, contract.Fail("invalid_transition", "extend the workspace review budget before resuming")
			}
			if r.Member != nil && b.Workspace.RecoveryBlocks[r.Member.Name] == "merged_target" {
				return contract.Receipt{}, contract.Fail("invalid_transition", "MR уже слит. Отмените Workspace и перенесите замечание в новую задачу.")
			}
			if r.Publication != nil && r.Publication.ReadyPending && (r.Member == nil || !b.Workspace.RecoveryBlocked(r.Member.Name)) {
				return contract.Receipt{}, contract.Fail("invalid_transition", "finish Draft recovery before resuming workspace")
			}
		}
	}
	b.Paused = a.Action == "pause"
	if !b.Paused && b.Workspace != nil && b.Workspace.Status == "attention_required" {
		b.Workspace.Status = "building"
		// Recheck identity and restore Draft before the queue can dispatch.
		if b.Workspace.Recovering() {
			b.Workspace.RecoveryBlocks = nil
			b.Workspace.Status = "reopening"
			b.Workspace.ClosedMRs = nil
		}
		b.Workspace.Message = ""
	}
	b.Revision++
	data, _ = json.Marshal(b)
	if _, err = tx.ExecContext(ctx, "UPDATE batches SET data=? WHERE id=?", data, id); err != nil {
		return contract.Receipt{}, err
	}
	if err = event(ctx, tx, id, b.Revision, "batch.changed", b); err != nil {
		return contract.Receipt{}, err
	}
	result := contract.Receipt{OperationID: a.OperationID, Accepted: true, BatchID: id, Revision: b.Revision}
	result.Action = &a
	if err = saveReceipt(ctx, tx, a.OperationID, digest, result); err != nil {
		return result, err
	}
	return result, s.Fault.Do("db.applyBatch", tx.Commit)
}

func (s *Store) Recover(ctx context.Context) error {
	snapshot, err := s.Snapshot(ctx)
	if err != nil {
		return err
	}
	for _, r := range snapshot.Runs {
		if r.Status != "running" {
			continue
		}
		if err = s.Update(ctx, r.ID, func(current *contract.Run) error {
			current.Status = "interrupted"
			current.Stop = &contract.Stop{Category: "interrupted", Message: "Контроллер перезапущен. Проверьте сохранённую работу и выполните resume"}
			return nil
		}); err != nil {
			return err
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT data FROM jobs")
	if err != nil {
		return err
	}
	interrupted := []contract.Job{}
	for rows.Next() {
		var data []byte
		var job contract.Job
		if err = rows.Scan(&data); err != nil {
			rows.Close()
			return err
		}
		if err = json.Unmarshal(data, &job); err != nil {
			rows.Close()
			return err
		}
		if job.Status == "running" || job.Status == "pending" {
			job.Status = "interrupted"
			job.FinishedAt = contract.Now()
			interrupted = append(interrupted, job)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, job := range interrupted {
		data, _ := json.Marshal(job)
		if _, err = tx.ExecContext(ctx, "UPDATE jobs SET data=? WHERE id=?", data, job.ID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE attempts SET status='interrupted',data=? WHERE id=?", data, job.AttemptID); err != nil {
			return err
		}
		if err = event(ctx, tx, job.RunID, 0, "job.finished", job); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "UPDATE attempts SET status='interrupted' WHERE status IN ('running','pending')")
	if err != nil {
		return err
	}
	return s.Fault.Do("db.recover", tx.Commit)
}
