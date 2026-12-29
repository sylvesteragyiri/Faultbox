package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// TypesensePeriod is the length of one history step.
const TypesensePeriod = 5 * time.Minute

// TypesenseTarget is a Typesense server to monitor. Endpoint is its address
// and API key as sealed ciphertext; callers must unseal it only to connect.
type TypesenseTarget struct {
	ID           int64
	Name         string
	Endpoint     []byte
	Enabled      bool
	AlertEnabled bool
	MemoryLimit  int64 // bytes Typesense may use, for example a container's limit; 0 for the whole machine
	SlowSearchMs int   // alert limit; 0 turns it off
	CreatedAt    time.Time
	UpdatedAt    time.Time
	LastChecked  time.Time
	LastError    string
	Failures     int // failed checks in a row
}

// What can be wrong with a Typesense server that answers.
const (
	TypesenseOutOfMemory = "out_of_memory"
	TypesenseOutOfDisk   = "out_of_disk"
	TypesenseNotReady    = "not_ready" // loading its data, or lagging behind
	TypesenseNoLeader    = "no_leader" // its cluster can't accept writes
)

// Roles of a Typesense node.
const (
	TypesenseLeader   = "leader"
	TypesenseFollower = "follower"
)

// TypesenseState is what the last answered check found. Figures the server
// didn't report are -1.
type TypesenseState struct {
	At            time.Time `json:"-"`
	Version       string    `json:"version"`
	Role          string    `json:"role"`    // "" for neither
	Problem       string    `json:"problem"` // "" when healthy
	MemoryUsed    int64     `json:"memory_used"`
	MemoryTotal   int64     `json:"memory_total"`
	ProcessMemory int64     `json:"process_memory"`
	SwapUsed      int64     `json:"swap_used"`
	DiskUsed      int64     `json:"disk_used"`
	DiskTotal     int64     `json:"disk_total"`
	CPUPercent    int64     `json:"cpu_percent"`
	SearchRate    int64     `json:"search_rate"` // per second, in tenths
	SearchUs      int64     `json:"search_us"`   // average time in microseconds
	WriteRate     int64     `json:"write_rate"`
	WriteUs       int64     `json:"write_us"`
	QueuedWrites  int64     `json:"queued_writes"`
}

// MemoryPercent is how full the memory is that Typesense may use, or -1.
func (s TypesenseState) MemoryPercent(limit int64) int64 {
	if limit > 0 {
		return typesensePercent(s.ProcessMemory, limit)
	}
	return typesensePercent(s.MemoryUsed, s.MemoryTotal)
}

// DiskPercent is how full the disk with Typesense's data is, or -1.
func (s TypesenseState) DiskPercent() int64 { return typesensePercent(s.DiskUsed, s.DiskTotal) }

func typesensePercent(used, total int64) int64 {
	if used < 0 || total <= 0 {
		return -1
	}
	return min(100, int64(float64(used)*100/float64(total)))
}

// TypesenseStatus pairs a server with what its last answered check found.
type TypesenseStatus struct {
	Target TypesenseTarget
	State  *TypesenseState // nil before the first
}

// MemoryPercent is how full its memory is, or -1.
func (s TypesenseStatus) MemoryPercent() int64 {
	if s.State == nil {
		return -1
	}
	return s.State.MemoryPercent(s.Target.MemoryLimit)
}

// DiskPercent is how full its disk is, or -1.
func (s TypesenseStatus) DiskPercent() int64 {
	if s.State == nil {
		return -1
	}
	return s.State.DiskPercent()
}

const typesenseStatusColumns = `id, name, endpoint, enabled, alert_enabled, memory_limit, slow_search_ms, created_at, updated_at,
	last_checked_at, last_error, failures, succeeded_at, state`

func scanTypesenseStatus(row interface{ Scan(...any) error }) (TypesenseStatus, error) {
	var (
		t                                    TypesenseTarget
		created, updated, checked, succeeded sql.NullInt64
		state                                string
	)
	err := row.Scan(&t.ID, &t.Name, &t.Endpoint, &t.Enabled, &t.AlertEnabled, &t.MemoryLimit, &t.SlowSearchMs, &created, &updated,
		&checked, &t.LastError, &t.Failures, &succeeded, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return TypesenseStatus{}, ErrNotFound
	}
	if err != nil {
		return TypesenseStatus{}, fmt.Errorf("read Typesense server: %w", err)
	}
	t.CreatedAt, t.UpdatedAt, t.LastChecked = fromNullMs(created), fromNullMs(updated), fromNullMs(checked)
	out := TypesenseStatus{Target: t}
	if succeeded.Valid {
		out.State = &TypesenseState{}
		if err := json.Unmarshal([]byte(state), out.State); err != nil {
			return TypesenseStatus{}, fmt.Errorf("read state of Typesense server %d: %w", t.ID, err)
		}
		out.State.At = fromMs(succeeded.Int64)
	}
	return out, nil
}

// TypesenseStatuses lists the servers by name, with their latest figures.
func (s *Store) TypesenseStatuses(ctx context.Context) ([]TypesenseStatus, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+typesenseStatusColumns+` FROM typesense_targets ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, fmt.Errorf("list Typesense servers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []TypesenseStatus
	for rows.Next() {
		st, err := scanTypesenseStatus(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// TypesenseStatus returns one server with its latest figures.
func (s *Store) TypesenseStatus(ctx context.Context, id int64) (TypesenseStatus, error) {
	return scanTypesenseStatus(s.reader.QueryRowContext(ctx, `SELECT `+typesenseStatusColumns+` FROM typesense_targets WHERE id = ?`, id))
}

// SaveTypesenseTarget inserts a server, or updates it when it has an ID. An
// empty endpoint keeps the saved one on update. A server whose alerts are
// turned off forgets what it was alerted about.
func (s *Store) SaveTypesenseTarget(ctx context.Context, t TypesenseTarget) (int64, error) {
	now := s.nowMs()
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if t.ID == 0 {
			return tx.QueryRowContext(ctx, `INSERT INTO typesense_targets
				(name, endpoint, enabled, alert_enabled, memory_limit, slow_search_ms, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`, t.Name, t.Endpoint, t.Enabled, t.AlertEnabled,
				t.MemoryLimit, t.SlowSearchMs, now, now).Scan(&t.ID)
		}
		res, err := tx.ExecContext(ctx, `UPDATE typesense_targets SET name = ?, enabled = ?, alert_enabled = ?, memory_limit = ?, slow_search_ms = ?,
			updated_at = ?, failures = 0, unhealthy_checks = 0, slow_checks = 0, endpoint = CASE WHEN ? THEN ? ELSE endpoint END WHERE id = ?`,
			t.Name, t.Enabled, t.AlertEnabled, t.MemoryLimit, t.SlowSearchMs, now, len(t.Endpoint) > 0, t.Endpoint, t.ID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNotFound
		}
		if !t.Enabled || !t.AlertEnabled {
			_, err = tx.ExecContext(ctx, `DELETE FROM typesense_alerts WHERE target_id = ?`, t.ID)
		}
		return err
	})
	switch {
	case isUniqueViolation(err):
		return 0, ErrConflict
	case errors.Is(err, ErrNotFound):
		return 0, ErrNotFound
	case err != nil:
		return 0, fmt.Errorf("save Typesense server: %w", err)
	}
	return t.ID, nil
}

// DeleteTypesenseTarget removes a server; its history goes with it.
func (s *Store) DeleteTypesenseTarget(ctx context.Context, id int64) error {
	return s.execOne(ctx, `DELETE FROM typesense_targets WHERE id = ?`, id)
}

// TypesenseStreaks counts the latest checks in a row that found the server
// unhealthy, and that saw searches over its limit. A check that saw no
// searches says nothing about their speed and doesn't end a streak.
type TypesenseStreaks struct{ Unhealthy, Slow int }

// RecordTypesenseCheck stores an answered check: the latest figures, and the
// 5-minute step it falls in, which keeps the highest ones.
func (s *Store) RecordTypesenseCheck(ctx context.Context, id int64, st TypesenseState) (TypesenseStreaks, error) {
	var streaks TypesenseStreaks
	state, err := json.Marshal(st)
	if err != nil {
		return streaks, fmt.Errorf("encode Typesense state: %w", err)
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var limit int64
		err := tx.QueryRowContext(ctx, `UPDATE typesense_targets SET last_checked_at = ?1, last_error = '', failures = 0, succeeded_at = ?1, state = ?2,
			unhealthy_checks = CASE WHEN ?3 THEN unhealthy_checks + 1 ELSE 0 END,
			slow_checks = CASE WHEN ?4 < 0 THEN slow_checks WHEN slow_search_ms > 0 AND ?4 > slow_search_ms * 1000 THEN slow_checks + 1 ELSE 0 END
			WHERE id = ?5 RETURNING unhealthy_checks, slow_checks, memory_limit`,
			st.At.UnixMilli(), string(state), st.Problem != "", st.SearchUs, id).Scan(&streaks.Unhealthy, &streaks.Slow, &limit)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("update Typesense server: %w", err)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO typesense_samples (target_id, period, checks, unhealthy, memory_percent, memory_used, memory_total,
				process_memory, swap_used, disk_percent, disk_used, disk_total, cpu_percent, search_rate, search_us, write_rate, write_us, queued_writes)
			VALUES (?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (target_id, period) DO UPDATE SET checks = checks + 1, unhealthy = unhealthy + excluded.unhealthy,
				memory_percent = MAX(memory_percent, excluded.memory_percent), memory_used = MAX(memory_used, excluded.memory_used),
				memory_total = MAX(memory_total, excluded.memory_total), process_memory = MAX(process_memory, excluded.process_memory),
				swap_used = MAX(swap_used, excluded.swap_used), disk_percent = MAX(disk_percent, excluded.disk_percent),
				disk_used = MAX(disk_used, excluded.disk_used), disk_total = MAX(disk_total, excluded.disk_total),
				cpu_percent = MAX(cpu_percent, excluded.cpu_percent), search_rate = MAX(search_rate, excluded.search_rate),
				search_us = MAX(search_us, excluded.search_us), write_rate = MAX(write_rate, excluded.write_rate),
				write_us = MAX(write_us, excluded.write_us), queued_writes = MAX(queued_writes, excluded.queued_writes)`,
			id, st.At.UTC().Truncate(TypesensePeriod).UnixMilli(), st.Problem != "", st.MemoryPercent(limit), st.MemoryUsed, st.MemoryTotal,
			st.ProcessMemory, st.SwapUsed, st.DiskPercent(), st.DiskUsed, st.DiskTotal, st.CPUPercent, st.SearchRate, st.SearchUs, st.WriteRate, st.WriteUs, st.QueuedWrites)
		if err != nil {
			return fmt.Errorf("store Typesense sample: %w", err)
		}
		return nil
	})
	return streaks, err
}

// RecordTypesenseFailure stores why a check failed and returns how many failed
// in a row. The last figures stay.
func (s *Store) RecordTypesenseFailure(ctx context.Context, id int64, at time.Time, reason string) (int, error) {
	return s.recordServerFailure(ctx, "typesense_targets", id, at, reason)
}

// TypesensePoint is one step of a server's history: the highest figures in it,
// -1 for unknown ones. Without checks, they mean nothing.
type TypesensePoint struct {
	At            time.Time
	Checks        int64
	Unhealthy     int64
	MemoryPercent int64
	MemoryUsed    int64
	MemoryTotal   int64
	ProcessMemory int64
	SwapUsed      int64
	DiskPercent   int64
	DiskUsed      int64
	DiskTotal     int64
	CPUPercent    int64
	SearchRate    int64
	SearchUs      int64
	WriteRate     int64
	WriteUs       int64
	QueuedWrites  int64
}

func (p *TypesensePoint) fields() []any {
	return []any{&p.Checks, &p.Unhealthy, &p.MemoryPercent, &p.MemoryUsed, &p.MemoryTotal, &p.ProcessMemory, &p.SwapUsed, &p.DiskPercent, &p.DiskUsed, &p.DiskTotal,
		&p.CPUPercent, &p.SearchRate, &p.SearchUs, &p.WriteRate, &p.WriteUs, &p.QueuedWrites}
}

// The figures of a step from the samples p in it, in TypesensePoint's order.
const typesensePointColumns = `SUM(p.checks), SUM(p.unhealthy), MAX(p.memory_percent), MAX(p.memory_used), MAX(p.memory_total), MAX(p.process_memory),
	MAX(p.swap_used), MAX(p.disk_percent), MAX(p.disk_used), MAX(p.disk_total), MAX(p.cpu_percent), MAX(p.search_rate), MAX(p.search_us),
	MAX(p.write_rate), MAX(p.write_us), MAX(p.queued_writes)`

// The figures the list of servers shows, in the same order.
const typesenseListColumns = `SUM(p.checks), 0, MAX(p.memory_percent), -1, -1, -1, -1, MAX(p.disk_percent), -1, -1, -1, MAX(p.search_rate), -1, -1, -1, -1`

var typesenseHistory = serverHistory[TypesensePoint]{"typesense_targets", "typesense_samples", (*TypesensePoint).fields, func(p *TypesensePoint) *time.Time { return &p.At }}

// TypesenseTrends returns every step of a window, oldest first, for all
// servers: their checks, memory, disk and searches, and no other figures.
// Servers without a sample in the window are absent.
func (s *Store) TypesenseTrends(ctx context.Context, w RedisWindow) (map[int64][]TypesensePoint, error) {
	return typesenseHistory.trends(ctx, s, w, typesenseListColumns, 0)
}

// TypesenseTrend returns every step of a window for one server, oldest first
// and with all figures, or nil without a sample in it.
func (s *Store) TypesenseTrend(ctx context.Context, w RedisWindow, targetID int64) ([]TypesensePoint, error) {
	trends, err := typesenseHistory.trends(ctx, s, w, typesensePointColumns, targetID)
	return trends[targetID], err
}

// TypesenseSamples returns a server's newest 5-minute steps, the latest first.
func (s *Store) TypesenseSamples(ctx context.Context, targetID int64, limit int) ([]TypesensePoint, error) {
	return typesenseHistory.latest(ctx, s, typesensePointColumns, targetID, limit)
}

// Rules a Typesense server can alert by.
const (
	TypesenseUnreachable = "unreachable"
	TypesenseUnhealthy   = "unhealthy"
	TypesenseMemory      = "memory"
	TypesenseDisk        = "disk"
	TypesenseSlow        = "slow"
)

// TypesenseAlerts returns a server's alerts by rule.
func (s *Store) TypesenseAlerts(ctx context.Context, targetID int64) (map[string]ServerAlert, error) {
	return s.serverAlerts(ctx, "typesense_alerts", targetID)
}

// SaveTypesenseAlert inserts or replaces a server's alert of one rule. A
// server that was just deleted is left alone.
func (s *Store) SaveTypesenseAlert(ctx context.Context, targetID int64, a ServerAlert) error {
	return s.saveServerAlert(ctx, "typesense_alerts", "typesense_targets", targetID, a)
}

// DeleteTypesenseAlert forgets a server's alert of one rule.
func (s *Store) DeleteTypesenseAlert(ctx context.Context, targetID int64, rule string) error {
	return s.deleteServerAlert(ctx, "typesense_alerts", targetID, rule)
}
