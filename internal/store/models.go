package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"reviewloop/internal/contract"
)

type ModelEntry struct {
	ID     string `json:"id"`
	Active bool   `json:"active"`
	contract.SavedModel
}

func (s *Store) Models(ctx context.Context) ([]ModelEntry, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT id,data,active FROM saved_models ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ModelEntry{}
	for rows.Next() {
		var e ModelEntry
		var data []byte
		if err = rows.Scan(&e.ID, &data, &e.Active); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(data, &e.SavedModel); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) Model(ctx context.Context, id string) (contract.SavedModel, error) {
	var m contract.SavedModel
	var data []byte
	err := s.DB.QueryRowContext(ctx, "SELECT data FROM saved_models WHERE id=?", id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return m, contract.Fail("not_found", "Модель удалена. Обнови список подключений.")
	}
	if err != nil {
		return m, err
	}
	err = json.Unmarshal(data, &m)
	return m, err
}

// Content IDs keep a selection stable across tab changes and request retries.
func (s *Store) ActivateModel(ctx context.Context, m contract.SavedModel) error {
	if err := m.Validate(); err != nil {
		return err
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE saved_models SET active=0 WHERE active=1"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO saved_models(id,data,active) VALUES(?,?,1) ON CONFLICT(id) DO UPDATE SET active=1", contract.Digest(m), data); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RemoveModel(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM saved_models WHERE id=?", id)
	return err
}
