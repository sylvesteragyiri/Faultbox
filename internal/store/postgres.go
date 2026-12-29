package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Defaults for a new PostgreSQL server's alerts.
const (
	DefaultPostgresStuckMinutes   = 5
	DefaultPostgresBlockedMinutes = 1
	DefaultPostgresIgnoreApps     = "pg_dump"
)

// PostgresPeriod is the length of one history step.
const PostgresPeriod = 5 * time.Minute

// PostgresTarget is a PostgreSQL server to monitor. Endpoint is sealed
// ciphertext, like RedisTarget's; callers must unseal it only to connect.
type PostgresTarget struct {
	ID           int64
	Name         string
	Endpoint     []byte
	Enabled      bool
	AlertEnabled bool
	// Alert limits; 0 turns one off. Sessions of the applications in
	// IgnoreApps, separated by commas, may run long.
	StuckMinutes   int
	BlockedMinutes int
	IgnoreApps     string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	LastChecked    time.Time
	LastError      string
	Failures       int // failed checks in a row
}

// PostgresSession is a session that is stuck, or that others wait for.
type PostgresSession struct {
	PID           int64   `json:"pid"`
	Database      string  `json:"database"`
	User          string  `json:"user"`
	Application   string  `json:"application"`
	State         string  `json:"state"`
	QueryMs       int64   `json:"query_ms"`       // 0 unless a query runs
	TransactionMs int64   `json:"transaction_ms"` // 0 without an open one
	Waiting       bool    `json:"waiting"`        // for a lock
	WaitingMs     int64   `json:"waiting_ms"`
	BlockedBy     []int64 `json:"blocked_by,omitempty"`
	Query         string  `json:"query"` // masked
}

// PostgresClient is who holds connections.
type PostgresClient struct {
	User        string `json:"user"`
	Application string `json:"application"`
	Database    string `json:"database"`
	Connections int64  `json:"connections"`
}

// PostgresState is what the last successful check found.
type PostgresState struct {
	At                time.Time
	Version           string
	StartedAt         time.Time
	Replica           bool
	MaxConnections    int64
	Connections       int64
	Active            int64
	Idle              int64
	IdleInTransaction int64
	LongestQueryMs    int64
	LongestTxMs       int64
	LongestBlockedMs  int64
	Blocked           int64
	SizeBytes         int64
	Sessions          []PostgresSession
	Clients           []PostgresClient
}

// Percent is the share of max_connections in use, at most 100.
func (s PostgresState) Percent() int64 { return postgresPercent(s.Connections, s.MaxConnections) }

// UptimeSeconds is how long the server had been up at the check.
func (s PostgresState) UptimeSeconds() int64 { return max(0, int64(s.At.Sub(s.StartedAt)/time.Second)) }

func postgresPercent(used, limit int64) int64 {
	if limit <= 0 {
		return 0
	}
	return min(100, used*100/limit)
}

// PostgresCounts is what happened between two checks.
type PostgresCounts struct {
	CoveredMs  int64
	Commits    int64
	Rollbacks  int64
	BlocksHit  int64
	BlocksRead int64
	TempBytes  int64
	Deadlocks  int64
}

// PostgresSize is the size of one database.
type PostgresSize struct {
	Database string
	Bytes    int64
}

// PostgresCheck is a successful check. Sizes is nil when they weren't read.
type PostgresCheck struct {
	TargetID int64
	State    PostgresState
	Counts   PostgresCounts
	Sizes    []PostgresSize
}

// PostgresStatus pairs a server with what its last successful check found.
type PostgresStatus struct {
	Target PostgresTarget
	State  *PostgresState // nil before the first
}

const postgresStatusColumns = `id, name, endpoint, enabled, alert_enabled, stuck_minutes, blocked_minutes, ignore_apps, created_at, updated_at,
	last_checked_at, last_error, failures, succeeded_at, version, started_at, replica, max_connections, connections, active, idle,
	idle_in_transaction, longest_query_ms, longest_transaction_ms, longest_blocked_ms, blocked, size_bytes, sessions, clients`

func scanPostgresStatus(row interface{ Scan(...any) error }) (PostgresStatus, error) {
	var (
		t                                    PostgresTarget
		s                                    PostgresState
		created, updated, checked, succeeded sql.NullInt64
		started                              int64
		sessions, clients                    string
	)
	err := row.Scan(&t.ID, &t.Name, &t.Endpoint, &t.Enabled, &t.AlertEnabled, &t.StuckMinutes, &t.BlockedMinutes, &t.IgnoreApps, &created, &updated,
		&checked, &t.LastError, &t.Failures, &succeeded, &s.Version, &started, &s.Replica, &s.MaxConnections, &s.Connections, &s.Active, &s.Idle,
		&s.IdleInTransaction, &s.LongestQueryMs, &s.LongestTxMs, &s.LongestBlockedMs, &s.Blocked, &s.SizeBytes, &sessions, &clients)
	if errors.Is(err, sql.ErrNoRows) {
		return PostgresStatus{}, ErrNotFound
	}
	if err != nil {
		return PostgresStatus{}, fmt.Errorf("read PostgreSQL server: %w", err)
	}
	t.CreatedAt, t.UpdatedAt, t.LastChecked = fromNullMs(created), fromNullMs(updated), fromNullMs(checked)
	out := PostgresStatus{Target: t}
	if succeeded.Valid {
		s.At, s.StartedAt = fromMs(succeeded.Int64), fromMs(started)
		if err := errors.Join(json.Unmarshal([]byte(sessions), &s.Sessions), json.Unmarshal([]byte(clients), &s.Clients)); err != nil {
			return PostgresStatus{}, fmt.Errorf("read sessions of PostgreSQL server %d: %w", t.ID, err)
		}
		out.State = &s
	}
	return out, nil
}

// PostgresStatuses lists the servers by name, with their latest figures.
func (s *Store) PostgresStatuses(ctx context.Context) ([]PostgresStatus, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+postgresStatusColumns+` FROM postgres_targets ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, fmt.Errorf("list PostgreSQL servers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []PostgresStatus
	for rows.Next() {
		st, err := scanPostgresStatus(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// PostgresStatus returns one server with its latest figures.
func (s *Store) PostgresStatus(ctx context.Context, id int64) (PostgresStatus, error) {
	return scanPostgresStatus(s.reader.QueryRowContext(ctx, `SELECT `+postgresStatusColumns+` FROM postgres_targets WHERE id = ?`, id))
}

// SavePostgresTarget inserts a server, or updates it when it has an ID. An
// empty endpoint keeps the saved one on update. A server whose alerts are
// turned off forgets what it was alerted about.
func (s *Store) SavePostgresTarget(ctx context.Context, t PostgresTarget) (int64, error) {
	now := s.nowMs()
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if t.ID == 0 {
			return tx.QueryRowContext(ctx, `INSERT INTO postgres_targets
				(name, endpoint, enabled, alert_enabled, stuck_minutes, blocked_minutes, ignore_apps, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`, t.Name, t.Endpoint, t.Enabled, t.AlertEnabled,
				t.StuckMinutes, t.BlockedMinutes, t.IgnoreApps, now, now).Scan(&t.ID)
		}
		res, err := tx.ExecContext(ctx, `UPDATE postgres_targets SET name = ?, enabled = ?, alert_enabled = ?, stuck_minutes = ?,
			blocked_minutes = ?, ignore_apps = ?, updated_at = ?, failures = 0, endpoint = CASE WHEN ? THEN ? ELSE endpoint END WHERE id = ?`,
			t.Name, t.Enabled, t.AlertEnabled, t.StuckMinutes, t.BlockedMinutes, t.IgnoreApps, now, len(t.Endpoint) > 0, t.Endpoint, t.ID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNotFound
		}
		if !t.Enabled || !t.AlertEnabled {
			_, err = tx.ExecContext(ctx, `DELETE FROM postgres_alerts WHERE target_id = ?`, t.ID)
		}
		return err
	})
	switch {
	case isUniqueViolation(err):
		return 0, ErrConflict
	case errors.Is(err, ErrNotFound):
		return 0, ErrNotFound
	case err != nil:
		return 0, fmt.Errorf("save PostgreSQL server: %w", err)
	}
	return t.ID, nil
}

// DeletePostgresTarget removes a server; its history goes with it.
func (s *Store) DeletePostgresTarget(ctx context.Context, id int64) error {
	return s.execOne(ctx, `DELETE FROM postgres_targets WHERE id = ?`, id)
}

// RecordPostgresCheck stores a successful check: the latest figures, and the
// 5-minute step it falls in, which keeps the highest levels and adds up the
// counts.
func (s *Store) RecordPostgresCheck(ctx context.Context, c PostgresCheck) error {
	st := c.State
	sessions, err := json.Marshal(orEmpty(st.Sessions))
	if err != nil {
		return fmt.Errorf("encode sessions: %w", err)
	}
	clients, err := json.Marshal(orEmpty(st.Clients))
	if err != nil {
		return fmt.Errorf("encode clients: %w", err)
	}
	at := st.At.UnixMilli()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		// Without new sizes, the last known one stays.
		err := tx.QueryRowContext(ctx, `UPDATE postgres_targets SET last_checked_at = ?1, last_error = '', failures = 0, succeeded_at = ?1, version = ?2,
			started_at = ?3, replica = ?4, max_connections = ?5, connections = ?6, active = ?7, idle = ?8, idle_in_transaction = ?9,
			longest_query_ms = ?10, longest_transaction_ms = ?11, longest_blocked_ms = ?12, blocked = ?13,
			size_bytes = CASE WHEN ?14 THEN ?15 ELSE size_bytes END, sessions = ?16, clients = ?17 WHERE id = ?18 RETURNING size_bytes`,
			at, st.Version, st.StartedAt.UnixMilli(), st.Replica, st.MaxConnections, st.Connections, st.Active, st.Idle, st.IdleInTransaction,
			st.LongestQueryMs, st.LongestTxMs, st.LongestBlockedMs, st.Blocked, c.Sizes != nil, st.SizeBytes, string(sessions), string(clients),
			c.TargetID).Scan(&st.SizeBytes)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("update PostgreSQL server: %w", err)
		}
		if err := addPostgresSample(ctx, tx, c.TargetID, st, c.Counts); err != nil {
			return err
		}
		if c.Sizes == nil {
			return nil
		}
		// A database that is gone goes from today's sizes too.
		day := at / dayMs
		if _, err := tx.ExecContext(ctx, `DELETE FROM postgres_database_sizes WHERE target_id = ? AND day = ?`, c.TargetID, day); err != nil {
			return fmt.Errorf("replace database sizes: %w", err)
		}
		for _, d := range c.Sizes {
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO postgres_database_sizes (target_id, day, database, size_bytes) VALUES (?, ?, ?, ?)`,
				c.TargetID, day, d.Database, d.Bytes); err != nil {
				return fmt.Errorf("store database size: %w", err)
			}
		}
		return nil
	})
}

func orEmpty[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

func addPostgresSample(ctx context.Context, tx *sql.Tx, target int64, st PostgresState, n PostgresCounts) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO postgres_samples (target_id, period, checks, connections, active, idle, idle_in_transaction, max_connections,
			longest_query_ms, longest_transaction_ms, blocked, size_bytes, covered_ms, commits, rollbacks, blocks_hit, blocks_read, temp_bytes, deadlocks)
		VALUES (?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (target_id, period) DO UPDATE SET checks = checks + 1,
			connections = MAX(connections, excluded.connections), active = MAX(active, excluded.active), idle = MAX(idle, excluded.idle),
			idle_in_transaction = MAX(idle_in_transaction, excluded.idle_in_transaction), max_connections = MAX(max_connections, excluded.max_connections),
			longest_query_ms = MAX(longest_query_ms, excluded.longest_query_ms),
			longest_transaction_ms = MAX(longest_transaction_ms, excluded.longest_transaction_ms),
			blocked = MAX(blocked, excluded.blocked), size_bytes = MAX(size_bytes, excluded.size_bytes),
			covered_ms = covered_ms + excluded.covered_ms, commits = commits + excluded.commits, rollbacks = rollbacks + excluded.rollbacks,
			blocks_hit = blocks_hit + excluded.blocks_hit, blocks_read = blocks_read + excluded.blocks_read,
			temp_bytes = temp_bytes + excluded.temp_bytes, deadlocks = deadlocks + excluded.deadlocks`,
		target, st.At.UTC().Truncate(PostgresPeriod).UnixMilli(), st.Connections, st.Active, st.Idle, st.IdleInTransaction, st.MaxConnections,
		st.LongestQueryMs, st.LongestTxMs, st.Blocked, st.SizeBytes, n.CoveredMs, n.Commits, n.Rollbacks, n.BlocksHit, n.BlocksRead, n.TempBytes, n.Deadlocks)
	if err != nil {
		return fmt.Errorf("store PostgreSQL sample: %w", err)
	}
	return nil
}

// RecordPostgresFailure stores why a check failed and returns how many failed
// in a row. The last figures stay.
func (s *Store) RecordPostgresFailure(ctx context.Context, id int64, at time.Time, reason string) (int, error) {
	var failures int
	err := s.writer.QueryRowContext(ctx, `UPDATE postgres_targets SET last_checked_at = ?, last_error = ?, failures = failures + 1 WHERE id = ? RETURNING failures`,
		at.UnixMilli(), reason, id).Scan(&failures)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("record failed PostgreSQL check: %w", err)
	}
	return failures, nil
}

// RecordPostgresFull stores that a server had no connection left, not even
// for Faultbox. It isn't unreachable: history shows every connection in use,
// if the limit is known from an earlier check.
func (s *Store) RecordPostgresFull(ctx context.Context, id int64, at time.Time, reason string) (limit int64, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var size int64
		err := tx.QueryRowContext(ctx, `UPDATE postgres_targets SET last_checked_at = ?, last_error = ?, failures = 0, connections = max_connections
			WHERE id = ? RETURNING max_connections, size_bytes`, at.UnixMilli(), reason, id).Scan(&limit, &size)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("record full PostgreSQL server: %w", err)
		}
		if limit == 0 {
			return nil
		}
		return addPostgresSample(ctx, tx, id, PostgresState{At: at, Connections: limit, MaxConnections: limit, SizeBytes: size}, PostgresCounts{})
	})
	return limit, err
}

// PostgresPoint is one step of a server's history: the highest levels in it,
// and the counts of all of it. Without checks, the figures are 0.
type PostgresPoint struct {
	At             time.Time
	Checks         int64
	Connections    int64
	MaxConnections int64
	Percent        int64
	Active         int64
	Idle           int64
	IdleInTx       int64
	LongestQueryMs int64
	LongestTxMs    int64
	Blocked        int64
	SizeBytes      int64
	PostgresCounts
}

// Transactions is how many ended, one way or the other.
func (n PostgresCounts) Transactions() int64 { return n.Commits + n.Rollbacks }

// PerMinute is the rate of transactions.
func (n PostgresCounts) PerMinute() int64 {
	if n.CoveredMs <= 0 {
		return 0
	}
	return (n.Transactions()*60_000 + n.CoveredMs/2) / n.CoveredMs
}

// HitPercent is the share of blocks found in PostgreSQL's own memory, in
// tenths of a percent, or -1 when none were read.
func (n PostgresCounts) HitPercent() int64 {
	total := n.BlocksHit + n.BlocksRead
	if total <= 0 {
		return -1
	}
	return int64(float64(n.BlocksHit) * 1000 / float64(total))
}

// The figures of a step from the samples p in it, in PostgresPoint's order.
const postgresPointColumns = `SUM(p.checks), MAX(p.connections), MAX(p.max_connections),
	MAX(CASE WHEN p.max_connections > 0 THEN MIN(100, p.connections * 100 / p.max_connections) ELSE 0 END), MAX(p.active), MAX(p.idle),
	MAX(p.idle_in_transaction), MAX(p.longest_query_ms), MAX(p.longest_transaction_ms), MAX(p.blocked), MAX(p.size_bytes), SUM(p.covered_ms),
	SUM(p.commits), SUM(p.rollbacks), SUM(p.blocks_hit), SUM(p.blocks_read), SUM(p.temp_bytes), SUM(p.deadlocks)`

func (p *PostgresPoint) fields() []any {
	return []any{&p.Checks, &p.Connections, &p.MaxConnections, &p.Percent, &p.Active, &p.Idle, &p.IdleInTx, &p.LongestQueryMs, &p.LongestTxMs,
		&p.Blocked, &p.SizeBytes, &p.CoveredMs, &p.Commits, &p.Rollbacks, &p.BlocksHit, &p.BlocksRead, &p.TempBytes, &p.Deadlocks}
}

// The figures the list of servers shows, in the same order. It reads the
// history of every server, so leaving out the rest halves the time.
const postgresListColumns = `SUM(p.checks), MAX(p.connections), MAX(p.max_connections),
	MAX(CASE WHEN p.max_connections > 0 THEN MIN(100, p.connections * 100 / p.max_connections) ELSE 0 END), 0, 0, 0, 0, 0, 0, 0, SUM(p.covered_ms),
	SUM(p.commits), SUM(p.rollbacks), 0, 0, 0, 0`

// PostgresTrends returns every step of a window, oldest first, for all
// servers: their checks, connections and transactions, and no other figures.
// Servers without a sample in the window are absent.
func (s *Store) PostgresTrends(ctx context.Context, w RedisWindow) (map[int64][]PostgresPoint, error) {
	return s.postgresTrends(ctx, w, postgresListColumns, 0)
}

// PostgresTrend returns every step of a window for one server, oldest first
// and with all figures, or nil without a sample in it.
func (s *Store) PostgresTrend(ctx context.Context, w RedisWindow, targetID int64) ([]PostgresPoint, error) {
	trends, err := s.postgresTrends(ctx, w, postgresPointColumns, targetID)
	return trends[targetID], err
}

func (s *Store) postgresTrends(ctx context.Context, w RedisWindow, columns string, targetID int64) (map[int64][]PostgresPoint, error) {
	from := w.from(s.now())
	//nolint:gosec // G202: columns is one of the two constants above
	rows, err := s.reader.QueryContext(ctx, `SELECT p.target_id, (p.period - ?1) / ?2 AS step, `+columns+`
		  FROM postgres_targets t JOIN postgres_samples p ON p.target_id = t.id AND p.period >= ?1
		 WHERE ?3 = 0 OR t.id = ?3
		 GROUP BY 1, 2`, from.UnixMilli(), w.Step.Milliseconds(), targetID)
	if err != nil {
		return nil, fmt.Errorf("read PostgreSQL history: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64][]PostgresPoint{}
	for rows.Next() {
		var (
			target int64
			i      int
			p      PostgresPoint
		)
		if err := rows.Scan(append([]any{&target, &i}, p.fields()...)...); err != nil {
			return nil, err
		}
		if i >= w.Steps { // the clock was set back
			continue
		}
		points := out[target]
		if points == nil {
			points = make([]PostgresPoint, w.Steps)
			for j := range points {
				points[j].At = from.Add(time.Duration(j) * w.Step)
			}
			out[target] = points
		}
		p.At = points[i].At
		points[i] = p
	}
	return out, rows.Err()
}

// PostgresSamples returns a server's newest 5-minute steps, the latest first.
func (s *Store) PostgresSamples(ctx context.Context, targetID int64, limit int) ([]PostgresPoint, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT p.period, `+postgresPointColumns+`
		FROM postgres_samples p WHERE p.target_id = ? GROUP BY p.period ORDER BY p.period DESC LIMIT ?`, targetID, limit)
	if err != nil {
		return nil, fmt.Errorf("read PostgreSQL samples: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []PostgresPoint
	for rows.Next() {
		var p PostgresPoint
		var at int64
		if err := rows.Scan(append([]any{&at}, p.fields()...)...); err != nil {
			return nil, err
		}
		p.At = fromMs(at)
		out = append(out, p)
	}
	return out, rows.Err()
}

// PostgresGrowth is a database's size, and what it was before if known.
type PostgresGrowth struct {
	PostgresSize
	Since  time.Time // the day Before is from; zero when there is none
	Before int64
}

// Change is how much the database grew, or shrank if negative.
func (g PostgresGrowth) Change() int64 { return g.Bytes - g.Before }

// PostgresSizes lists a server's databases, the largest first, with their
// size on the first known day of the last days.
func (s *Store) PostgresSizes(ctx context.Context, targetID int64, days int) ([]PostgresGrowth, error) {
	first := s.nowMs()/dayMs - int64(days)
	rows, err := s.reader.QueryContext(ctx, `
		WITH last AS (SELECT MAX(day) AS day FROM postgres_database_sizes WHERE target_id = ?1),
		     before AS (SELECT d.database, d.size_bytes, MIN(d.day) AS day FROM postgres_database_sizes d JOIN last ON d.day < last.day
		                 WHERE d.target_id = ?1 AND d.day >= ?2 GROUP BY d.database)
		SELECT s.database, s.size_bytes, b.day, COALESCE(b.size_bytes, 0)
		  FROM postgres_database_sizes s LEFT JOIN before b ON b.database = s.database
		 WHERE s.target_id = ?1 AND s.day = (SELECT day FROM last)
		 ORDER BY s.size_bytes DESC, s.database`, targetID, first)
	if err != nil {
		return nil, fmt.Errorf("read database sizes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []PostgresGrowth
	for rows.Next() {
		var g PostgresGrowth
		var day sql.NullInt64
		if err := rows.Scan(&g.Database, &g.Bytes, &day, &g.Before); err != nil {
			return nil, err
		}
		if day.Valid {
			g.Since = fromMs(day.Int64 * dayMs)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Rules a PostgreSQL server can alert by.
const (
	PostgresUnreachable = "unreachable"
	PostgresConnections = "connections"
	PostgresStuck       = "stuck"
	PostgresBlocked     = "blocked"
)

// PostgresAlert is what a server was last alerted about by one rule.
type PostgresAlert struct {
	Rule      string
	Level     int64 // percent for connections, otherwise 1
	Active    bool
	AlertedAt time.Time
	ClearedAt time.Time // when it ended; zero while active
}

// PostgresAlerts returns a server's alerts by rule.
func (s *Store) PostgresAlerts(ctx context.Context, targetID int64) (map[string]PostgresAlert, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT rule, level, active, alerted_at, cleared_at FROM postgres_alerts WHERE target_id = ?`, targetID)
	if err != nil {
		return nil, fmt.Errorf("read PostgreSQL alerts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]PostgresAlert{}
	for rows.Next() {
		var a PostgresAlert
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

// SavePostgresAlert inserts or replaces a server's alert of one rule. A
// server that was just deleted is left alone.
func (s *Store) SavePostgresAlert(ctx context.Context, targetID int64, a PostgresAlert) error {
	cleared := sql.NullInt64{Int64: a.ClearedAt.UnixMilli(), Valid: !a.ClearedAt.IsZero()}
	_, err := s.writer.ExecContext(ctx, `INSERT INTO postgres_alerts (target_id, rule, level, active, alerted_at, cleared_at)
		SELECT id, ?, ?, ?, ?, ? FROM postgres_targets WHERE id = ?
		ON CONFLICT (target_id, rule) DO UPDATE SET level = excluded.level, active = excluded.active, alerted_at = excluded.alerted_at, cleared_at = excluded.cleared_at`,
		a.Rule, a.Level, a.Active, a.AlertedAt.UnixMilli(), cleared, targetID)
	if err != nil {
		return fmt.Errorf("save PostgreSQL alert: %w", err)
	}
	return nil
}

// DeletePostgresAlert forgets a server's alert of one rule.
func (s *Store) DeletePostgresAlert(ctx context.Context, targetID int64, rule string) error {
	if _, err := s.writer.ExecContext(ctx, `DELETE FROM postgres_alerts WHERE target_id = ? AND rule = ?`, targetID, rule); err != nil {
		return fmt.Errorf("forget PostgreSQL alert: %w", err)
	}
	return nil
}
