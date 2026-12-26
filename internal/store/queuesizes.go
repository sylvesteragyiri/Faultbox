package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Queue sizes: how many jobs wait in each of the apps' queues and for how
// long the oldest has. Job runs only show jobs that a worker picked up, so
// this is what tells when workers are behind or have stopped. The SDK
// reports once a minute.

const (
	// MaxQueues is how many queues are kept per project. Further ones aren't
	// stored: an app that makes up queue names must not fill the database.
	MaxQueues = 100

	// QueueFresh is how old a queue's last report may be for it to still
	// describe the present: one that is due every minute, with room for two
	// to go missing.
	QueueFresh = 3 * time.Minute
)

// NewQueueSize is one report about one queue. Nil means the app can't tell.
type NewQueueSize struct {
	Environment  string
	Connection   string
	Queue        string
	At           time.Time
	Pending      int64
	Delayed      *int64
	Reserved     *int64
	OldestWaitMs *int64
}

func ingestQueueSizes(ctx context.Context, tx *sql.Tx, projectID, now int64, sizes []NewQueueSize) error {
	known := -1 // the project's queues, counted when a new one comes up
	for _, q := range sizes {
		at := q.At.UnixMilli()
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM app_queues WHERE project_id = ? AND environment = ? AND connection = ? AND queue = ?`,
			projectID, q.Environment, q.Connection, q.Queue).Scan(&id)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if known < 0 {
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM app_queues WHERE project_id = ?`, projectID).Scan(&known); err != nil {
					return fmt.Errorf("count queues: %w", err)
				}
			}
			if known >= MaxQueues {
				continue
			}
			known++
			if err := tx.QueryRowContext(ctx,
				`INSERT INTO app_queues (project_id, environment, connection, queue, sampled_at, reported_at, pending, delayed, reserved, oldest_wait_ms)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
				projectID, q.Environment, q.Connection, q.Queue, at, now, q.Pending, q.Delayed, q.Reserved, q.OldestWaitMs).Scan(&id); err != nil {
				return fmt.Errorf("store queue: %w", err)
			}
		case err != nil:
			return fmt.Errorf("find queue: %w", err)
		default:
			if _, err := tx.ExecContext(ctx, `UPDATE app_queues SET reported_at = ? WHERE id = ?`, now, id); err != nil {
				return fmt.Errorf("store queue: %w", err)
			}
			// Reports can arrive out of order; the newest one counts.
			if _, err := tx.ExecContext(ctx,
				`UPDATE app_queues SET sampled_at = ?1, pending = ?2, delayed = ?3, reserved = ?4, oldest_wait_ms = ?5 WHERE id = ?6 AND sampled_at <= ?1`,
				at, q.Pending, q.Delayed, q.Reserved, q.OldestWaitMs, id); err != nil {
				return fmt.Errorf("store queue: %w", err)
			}
		}
		// An app with a scheduler on every server reports a queue several
		// times a minute. They all saw the same queue, so the last one stays.
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO app_queue_samples (queue_id, minute, pending, oldest_wait_ms) VALUES (?, ?, ?, ?)
			 ON CONFLICT (queue_id, minute) DO UPDATE SET pending = excluded.pending, oldest_wait_ms = excluded.oldest_wait_ms`,
			id, at-at%time.Minute.Milliseconds(), q.Pending, q.OldestWaitMs); err != nil {
			return fmt.Errorf("store queue sample: %w", err)
		}
	}
	return nil
}

// QueueSize is a queue's last report.
type QueueSize struct {
	ID           int64
	ProjectID    int64
	Environment  string
	Connection   string
	Queue        string
	ReportedAt   time.Time
	Fresh        bool // the report still describes the present
	Pending      int64
	Delayed      *int64
	Reserved     *int64
	OldestWaitMs *int64
	Trend        []int64 // waiting jobs over the last hour, oldest first
}

// QueueSizeTotals counts the queues in scope.
type QueueSizeTotals struct {
	Queues     int
	Fresh      int
	Pending    int64     // over the fresh ones
	ReportedAt time.Time // the last report, however old; zero for none
}

// QueueSizes lists queues, the longest waits first and those without a
// recent report last, and counts them all.
func (s *Store) QueueSizes(ctx context.Context, sc TelemetryScope, limit int) ([]QueueSize, QueueSizeTotals, error) {
	var totals QueueSizeTotals
	now := s.now()
	where, args := sc.where("reported_at", 0)
	//nolint:gosec // G202: where is built from constants
	query := `SELECT id, project_id, environment, connection, queue, reported_at, reported_at >= ?1 AS fresh, pending, delayed, reserved, oldest_wait_ms,
		          COUNT(*) OVER (), COUNT(*) FILTER (WHERE reported_at >= ?1) OVER (),
		          COALESCE(SUM(pending) FILTER (WHERE reported_at >= ?1) OVER (), 0), MAX(reported_at) OVER ()
		   FROM app_queues` + where + `
		  ORDER BY fresh DESC, COALESCE(oldest_wait_ms, 0) DESC, pending DESC, queue, connection, id LIMIT ?`
	rows, err := s.reader.QueryContext(ctx, query, append(append([]any{now.Add(-QueueFresh).UnixMilli()}, args...), limit)...)
	if err != nil {
		return nil, totals, fmt.Errorf("list queues: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []QueueSize
	index := map[int64]int{}
	ids := []any{now.Add(-time.Hour).UnixMilli()}
	for rows.Next() {
		var (
			q              QueueSize
			reported, last int64
		)
		if err := rows.Scan(&q.ID, &q.ProjectID, &q.Environment, &q.Connection, &q.Queue, &reported, &q.Fresh, &q.Pending, &q.Delayed, &q.Reserved, &q.OldestWaitMs,
			&totals.Queues, &totals.Fresh, &totals.Pending, &last); err != nil {
			return nil, totals, err
		}
		q.ReportedAt, totals.ReportedAt = fromMs(reported), fromMs(last)
		index[q.ID] = len(out)
		ids = append(ids, q.ID)
		out = append(out, q)
	}
	if err := rows.Err(); err != nil || len(out) == 0 {
		return nil, totals, err
	}
	//nolint:gosec // G202: only placeholders are added
	samples, err := s.reader.QueryContext(ctx, `SELECT queue_id, pending FROM app_queue_samples
		 WHERE minute >= ? AND queue_id IN (?`+strings.Repeat(", ?", len(out)-1)+`) ORDER BY queue_id, minute`, ids...)
	if err != nil {
		return nil, totals, fmt.Errorf("read queue samples: %w", err)
	}
	defer func() { _ = samples.Close() }()
	for samples.Next() {
		var id, pending int64
		if err := samples.Scan(&id, &pending); err != nil {
			return nil, totals, err
		}
		q := &out[index[id]]
		q.Trend = append(q.Trend, pending)
	}
	return out, totals, samples.Err()
}

// ---- alerts ----

// QueueLevel is what the last two reports about a queue agree on: it had at
// least Min and at most Max. One report alone can be a burst that is gone a
// minute later, or a worker catching its breath.
type QueueLevel struct {
	QueueID     int64
	ProjectID   int64
	Environment string
	Connection  string
	Queue       string
	Pending     int64 // in the last report
	WaitMs      int64
	MinPending  int64
	MaxPending  int64
	MinWaitMs   int64
	MaxWaitMs   int64
}

// QueueLevels returns every queue that is still being reported, two minutes
// in a row. Nothing can be said about the others.
func (s *Store) QueueLevels(ctx context.Context) ([]QueueLevel, error) {
	rows, err := s.reader.QueryContext(ctx,
		`SELECT q.id, q.project_id, q.environment, q.connection, q.queue, q.pending, COALESCE(q.oldest_wait_ms, 0),
		        MIN(s.pending), MAX(s.pending), MIN(COALESCE(s.oldest_wait_ms, 0)), MAX(COALESCE(s.oldest_wait_ms, 0))
		   FROM app_queues q
		   JOIN app_queue_samples s ON s.queue_id = q.id AND s.minute IN (
		        SELECT minute FROM app_queue_samples WHERE queue_id = q.id AND minute <= q.sampled_at ORDER BY minute DESC LIMIT 2)
		  WHERE q.reported_at >= ? AND s.minute > q.sampled_at - ?
		  GROUP BY q.id HAVING COUNT(*) = 2
		  ORDER BY q.id`, s.now().Add(-QueueFresh).UnixMilli(), (QueueFresh + time.Minute).Milliseconds())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []QueueLevel
	for rows.Next() {
		var q QueueLevel
		if err := rows.Scan(&q.QueueID, &q.ProjectID, &q.Environment, &q.Connection, &q.Queue, &q.Pending, &q.WaitMs,
			&q.MinPending, &q.MaxPending, &q.MinWaitMs, &q.MaxWaitMs); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// QueueRule is what a queue alert is about.
type QueueRule string

// The rules.
const (
	QueueRuleWait QueueRule = "wait" // the oldest job has waited too long
	QueueRuleSize QueueRule = "size" // too many jobs are waiting
)

// QueueAlertKey identifies what a channel was alerted about.
type QueueAlertKey struct {
	ChannelID int64
	QueueID   int64
	Rule      QueueRule
}

// QueueAlert is the state of one alert.
type QueueAlert struct {
	QueueAlertKey
	Active    bool // it hasn't recovered yet
	AlertedAt time.Time
}

// QueueAlerts returns every stored alert state.
func (s *Store) QueueAlerts(ctx context.Context) ([]QueueAlert, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT channel_id, queue_id, rule, active, alerted_at FROM queue_alerts`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []QueueAlert
	for rows.Next() {
		var (
			a  QueueAlert
			at int64
		)
		if err := rows.Scan(&a.ChannelID, &a.QueueID, &a.Rule, &a.Active, &at); err != nil {
			return nil, err
		}
		a.AlertedAt = fromMs(at)
		out = append(out, a)
	}
	return out, rows.Err()
}

// SaveQueueAlert stores an alert's state.
func (s *Store) SaveQueueAlert(ctx context.Context, a QueueAlert) error {
	_, err := s.writer.ExecContext(ctx,
		`INSERT INTO queue_alerts (channel_id, queue_id, rule, active, alerted_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (channel_id, queue_id, rule) DO UPDATE SET active = excluded.active, alerted_at = excluded.alerted_at`,
		a.ChannelID, a.QueueID, a.Rule, a.Active, a.AlertedAt.UnixMilli())
	return err
}

// DeleteQueueAlert forgets an alert.
func (s *Store) DeleteQueueAlert(ctx context.Context, k QueueAlertKey) error {
	_, err := s.writer.ExecContext(ctx, `DELETE FROM queue_alerts WHERE channel_id = ? AND queue_id = ? AND rule = ?`, k.ChannelID, k.QueueID, k.Rule)
	return err
}
