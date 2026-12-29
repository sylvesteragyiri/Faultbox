package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// PostgresTarget is a PostgreSQL server to monitor. Endpoint is sealed
// ciphertext, like RedisTarget's; callers must unseal it only to connect.
type PostgresTarget struct {
	ID           int64
	Name         string
	Endpoint     []byte
	Enabled      bool
	AlertEnabled bool
	CreatedAt    time.Time
	UpdatedAt    time.Time
	LastChecked  time.Time
	LastError    string
}

// PostgresTargets lists the servers by name without decrypting their endpoints.
func (s *Store) PostgresTargets(ctx context.Context) ([]PostgresTarget, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT id, name, endpoint, enabled, alert_enabled, created_at, updated_at, last_checked_at, last_error
		FROM postgres_targets ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, fmt.Errorf("list PostgreSQL servers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []PostgresTarget
	for rows.Next() {
		var t PostgresTarget
		var created, updated, checked sql.NullInt64
		if err := rows.Scan(&t.ID, &t.Name, &t.Endpoint, &t.Enabled, &t.AlertEnabled, &created, &updated, &checked, &t.LastError); err != nil {
			return nil, fmt.Errorf("read PostgreSQL server: %w", err)
		}
		t.CreatedAt, t.UpdatedAt, t.LastChecked = fromNullMs(created), fromNullMs(updated), fromNullMs(checked)
		out = append(out, t)
	}
	return out, rows.Err()
}

// SavePostgresTarget inserts a server, or updates it when it has an ID. An
// empty endpoint keeps the saved one on update.
func (s *Store) SavePostgresTarget(ctx context.Context, t PostgresTarget) (int64, error) {
	now := s.nowMs()
	if t.ID == 0 {
		res, err := s.writer.ExecContext(ctx, `INSERT INTO postgres_targets (name, endpoint, enabled, alert_enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)`, t.Name, t.Endpoint, t.Enabled, t.AlertEnabled, now, now)
		if isUniqueViolation(err) {
			return 0, ErrConflict
		}
		if err != nil {
			return 0, fmt.Errorf("add PostgreSQL server: %w", err)
		}
		return res.LastInsertId()
	}
	res, err := s.writer.ExecContext(ctx, `UPDATE postgres_targets SET name = ?, enabled = ?, alert_enabled = ?, updated_at = ?,
		endpoint = CASE WHEN ? THEN ? ELSE endpoint END WHERE id = ?`,
		t.Name, t.Enabled, t.AlertEnabled, now, len(t.Endpoint) > 0, t.Endpoint, t.ID)
	if isUniqueViolation(err) {
		return 0, ErrConflict
	}
	if err != nil {
		return 0, fmt.Errorf("update PostgreSQL server: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, ErrNotFound
	}
	return t.ID, nil
}
