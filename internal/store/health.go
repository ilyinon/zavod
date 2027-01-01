package store

import (
	"context"
	"database/sql"
	"errors"
)

func (s *Store) Health(ctx context.Context, id string) (string, error) {
	var reason string
	err := s.DB.QueryRowContext(ctx, "SELECT data FROM connection_health WHERE id=?", id).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return reason, err
}
func (s *Store) StopConnection(ctx context.Context, id, reason string) error {
	err := s.exec(ctx, "db.stopConnection", "INSERT INTO connection_health(id,data) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", id, reason)
	return err
}
func (s *Store) RestoreConnection(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM connection_health WHERE id=?", id)
	return err
}
