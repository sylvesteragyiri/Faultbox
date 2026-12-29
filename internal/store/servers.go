package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// What the monitored PostgreSQL and Typesense servers share: their history in
// steps, and what was alerted about. Table and column names are constants of
// this package.

// ServerAlert is what a server was last alerted about by one rule.
type ServerAlert struct {
	Rule      string
	Level     int64 // percent for a limit, otherwise 1 or more
	Active    bool
	AlertedAt time.Time
	ClearedAt time.Time // when it ended; zero while active
}

func (s *Store) serverAlerts(ctx context.Context, table string, targetID int64) (map[string]ServerAlert, error) {
	//nolint:gosec // G202: a table name of this package
	rows, err := s.reader.QueryContext(ctx, `SELECT rule, level, active, alerted_at, cleared_at FROM `+table+` WHERE target_id = ?`, targetID)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]ServerAlert{}
	for rows.Next() {
		var a ServerAlert
		var alerted int64
		var cleared sql.NullInt64
		if err := rows.Scan(&a.Rule, &a.Level, &a.Active, &alerted, &cleared); err != nil {
			return nil, err
		}
		a.AlertedAt, a.ClearedAt = fromMs(alerted), fromNullMs(cleared)
		out[a.Rule] = a
	}
	return out, rows.Err()
}

// saveServerAlert leaves a server that was just deleted alone.
func (s *Store) saveServerAlert(ctx context.Context, table, targets string, targetID int64, a ServerAlert) error {
	cleared := sql.NullInt64{Int64: a.ClearedAt.UnixMilli(), Valid: !a.ClearedAt.IsZero()}
	//nolint:gosec // G202: table names of this package
	_, err := s.writer.ExecContext(ctx, `INSERT INTO `+table+` (target_id, rule, level, active, alerted_at, cleared_at)
		SELECT id, ?, ?, ?, ?, ? FROM `+targets+` WHERE id = ?
		ON CONFLICT (target_id, rule) DO UPDATE SET level = excluded.level, active = excluded.active, alerted_at = excluded.alerted_at, cleared_at = excluded.cleared_at`,
		a.Rule, a.Level, a.Active, a.AlertedAt.UnixMilli(), cleared, targetID)
	if err != nil {
		return fmt.Errorf("save in %s: %w", table, err)
	}
	return nil
}

func (s *Store) deleteServerAlert(ctx context.Context, table string, targetID int64, rule string) error {
	//nolint:gosec // G202: a table name of this package
	if _, err := s.writer.ExecContext(ctx, `DELETE FROM `+table+` WHERE target_id = ? AND rule = ?`, targetID, rule); err != nil {
		return fmt.Errorf("delete from %s: %w", table, err)
	}
	return nil
}

// recordServerFailure stores why a check failed and returns how many failed in
// a row. The last figures stay.
func (s *Store) recordServerFailure(ctx context.Context, targets string, id int64, at time.Time, reason string) (int, error) {
	var failures int
	//nolint:gosec // G202: a table name of this package
	err := s.writer.QueryRowContext(ctx, `UPDATE `+targets+` SET last_checked_at = ?, last_error = ?, failures = failures + 1 WHERE id = ? RETURNING failures`,
		at.UnixMilli(), reason, id).Scan(&failures)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("record a failed check in %s: %w", targets, err)
	}
	return failures, nil
}

// serverHistory reads one kind of server's samples into steps of type P.
type serverHistory[P any] struct {
	targets, samples string
	fields           func(*P) []any      // where a row's columns go
	at               func(*P) *time.Time // when the step began
}

// trends returns every step of a window, oldest first, for all servers or for
// one. Servers without a sample in the window are absent.
func (h serverHistory[P]) trends(ctx context.Context, s *Store, w RedisWindow, columns string, targetID int64) (map[int64][]P, error) {
	from := w.from(s.now())
	//nolint:gosec // G202: names and columns are constants of this package
	rows, err := s.reader.QueryContext(ctx, `SELECT p.target_id, (p.period - ?1) / ?2 AS step, `+columns+`
		  FROM `+h.targets+` t JOIN `+h.samples+` p ON p.target_id = t.id AND p.period >= ?1
		 WHERE ?3 = 0 OR t.id = ?3
		 GROUP BY 1, 2`, from.UnixMilli(), w.Step.Milliseconds(), targetID)
	if err != nil {
		return nil, fmt.Errorf("read trends of %s: %w", h.samples, err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64][]P{}
	for rows.Next() {
		var (
			target int64
			i      int
			p      P
		)
		if err := rows.Scan(append([]any{&target, &i}, h.fields(&p)...)...); err != nil {
			return nil, err
		}
		if i >= w.Steps { // the clock was set back
			continue
		}
		points := out[target]
		if points == nil {
			points = make([]P, w.Steps)
			for j := range points {
				*h.at(&points[j]) = from.Add(time.Duration(j) * w.Step)
			}
			out[target] = points
		}
		*h.at(&p) = *h.at(&points[i])
		points[i] = p
	}
	return out, rows.Err()
}

// latest returns a server's newest samples, the latest first.
func (h serverHistory[P]) latest(ctx context.Context, s *Store, columns string, targetID int64, limit int) ([]P, error) {
	//nolint:gosec // G202: names and columns are constants of this package
	rows, err := s.reader.QueryContext(ctx, `SELECT p.period, `+columns+`
		FROM `+h.samples+` p WHERE p.target_id = ? GROUP BY p.period ORDER BY p.period DESC LIMIT ?`, targetID, limit)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", h.samples, err)
	}
	defer func() { _ = rows.Close() }()
	var out []P
	for rows.Next() {
		var p P
		var at int64
		if err := rows.Scan(append([]any{&at}, h.fields(&p)...)...); err != nil {
			return nil, err
		}
		*h.at(&p) = fromMs(at)
		out = append(out, p)
	}
	return out, rows.Err()
}
