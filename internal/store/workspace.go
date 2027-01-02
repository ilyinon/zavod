package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"reviewloop/internal/contract"
)

func (s *Store) WorkspaceIDs(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM batches WHERE json_extract(CAST(data AS TEXT),'$.workspace.status') NOT IN ('delivered','verified_local','cancelled') ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
func readBatch(ctx context.Context, tx *sql.Tx, id string) (contract.Batch, error) {
	var b contract.Batch
	var raw []byte
	if err := tx.QueryRowContext(ctx, "SELECT data FROM batches WHERE id=?", id).Scan(&raw); err != nil {
		return b, err
	}
	err := json.Unmarshal(raw, &b)
	return b, err
}
func (s *Store) Workspace(ctx context.Context, id string) (contract.Batch, []contract.Run, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contract.Batch{}, nil, err
	}
	defer tx.Rollback()
	b, err := readBatch(ctx, tx, id)
	if err != nil {
		return b, nil, err
	}
	if b.Workspace == nil {
		return b, nil, contract.Fail("invalid_input", "not a workspace")
	}
	runs := make([]contract.Run, len(b.RunIDs))
	for i, key := range b.RunIDs {
		r, err := readRun(ctx, tx, key)
		if err != nil {
			return b, nil, err
		}
		if r.BatchID != id || r.Member == nil {
			return b, nil, contract.Fail("evidence_stale", "invalid membership")
		}
		runs[i] = r
	}
	return b, runs, nil
}
func writeWorkspace(ctx context.Context, tx *sql.Tx, b contract.Batch) error {
	b.Revision++
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE batches SET data=? WHERE id=?", data, b.ID); err != nil {
		return err
	}
	return event(ctx, tx, b.ID, b.Revision, "batch.changed", b)
}

// SaveWorkspace guards the entire revision vector. Cancellation, a pause
// or a new input invalidates every outstanding group approval.
func (s *Store) SaveWorkspace(ctx context.Context, b contract.Batch, runs []contract.Run) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	prior, err := readBatch(ctx, tx, b.ID)
	if err != nil {
		return err
	}
	if prior.Revision != b.Revision || prior.Workspace == nil || len(runs) != len(prior.RunIDs) {
		return contract.Fail("revision_conflict", "workspace changed")
	}
	for i, r := range runs {
		cur, err := readRun(ctx, tx, prior.RunIDs[i])
		if err != nil {
			return err
		}
		if r.ID != cur.ID || cur.Revision != r.Revision || cur.BatchID != b.ID {
			return contract.Fail("revision_conflict", "workspace member changed")
		}
		if cur.Status != "delivered" && r.Status == "delivered" {
			if err = scheduleDeliveryScan(ctx, tx, r); err != nil {
				return err
			}
		}
		if contract.Digest(cur) != contract.Digest(r) {
			if err = writeRun(ctx, tx, &r, "workspace.changed"); err != nil {
				return err
			}
		}
	}
	if err = writeWorkspace(ctx, tx, b); err != nil {
		return err
	}
	return s.Fault.Do("db.workspace", tx.Commit)
}

// Cancel or resume a dependency graph atomically. Retain stopped gates
// (including human approval) and never dispatch previously blocked nodes.
func changeWorkspaceState(ctx context.Context, tx *sql.Tx, r *contract.Run, action string, prior contract.WorkspaceSuspension) error {
	b, err := readBatch(ctx, tx, r.BatchID)
	if err != nil {
		return err
	}
	w := b.Workspace
	if action == "cancel" {
		w.SuspendedStatus = w.Status
		w.Status = "cancelled"
	} else {
		if w.Status != "cancelled" || w.SuspendedStatus == "" {
			return contract.Fail("invalid_transition", "workspace is not suspended")
		}
		for _, reason := range w.RecoveryBlocks {
			if reason == "merged_target" {
				return contract.Fail("invalid_transition", "MR уже слит. Перенесите замечание в новую задачу.")
			}
		}
		w.Status = w.SuspendedStatus
		w.SuspendedStatus = ""
		if err := checkRunIssue(ctx, tx, r); err != nil {
			return err
		}
	}
	for _, id := range b.RunIDs {
		member := r
		previous := prior
		if id != r.ID {
			peer, err := readRun(ctx, tx, id)
			if err != nil {
				return err
			}
			member = &peer
			previous = contract.WorkspaceSuspension{Status: peer.Status, Stop: peer.Stop}
		}
		if action == "cancel" {
			member.Member.Suspended = &previous
			member.Status = "cancelled"
			member.Stop = r.Stop
			member.NextPoll = 0
			if member.Publication != nil && !member.Member.Merged {
				member.Publication.Ready = false
			}
		} else {
			old := member.Member.Suspended
			if old == nil || member.Publication != nil && member.Publication.ReadyPending {
				return contract.Fail("invalid_transition", "finish Draft recovery before resuming workspace")
			}
			member.Status, member.Stop = old.Status, old.Stop
			member.Member.Suspended = nil
			if member.Status == "running" {
				member.Status = "queued"
			}
			member.CIDeadline = 0
		}
		if id != r.ID {
			if err = writeRun(ctx, tx, member, "workspace.changed"); err != nil {
				return err
			}
		}
	}
	return writeWorkspace(ctx, tx, b)
}

// A new repair round invalidates the aggregate and returns its peers to
// the joint review barrier before any further delivery can be recorded.
func reopenWorkspace(ctx context.Context, tx *sql.Tx, r *contract.Run) error {
	b, err := readBatch(ctx, tx, r.BatchID)
	if err != nil {
		return err
	}
	if b.Workspace.Status != "delivered" {
		return contract.Fail("invalid_transition", "workspace already reopened")
	}
	b.Workspace.Status = "reopening"
	b.Workspace.Verified = ""
	b.Workspace.Evidence = nil
	for _, id := range b.RunIDs {
		member := r
		if id != r.ID {
			peer, err := readRun(ctx, tx, id)
			if err != nil {
				return err
			}
			member = &peer
			member.Status = "workspace_local"
			member.Phase = "publish"
		}
		if member.Member.Merged {
			member.Status = "workspace_ci"
			member.Phase = "verify_delivery"
		} else {
			member.Member.Approved = ""
			// Preserve the delivery receipt until the coordinator checks
			// whether the peer has already merged.
			member.Publication.Ready = false
			member.Publication.ReadyPending = true
		}
		if id != r.ID {
			if err := writeRun(ctx, tx, member, "workspace.changed"); err != nil {
				return err
			}
		}
	}
	return writeWorkspace(ctx, tx, b)
}
