package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// RedisTarget is a configured Redis instance. Endpoint is sealed ciphertext;
// callers must unseal it only when they need to connect.
type RedisTarget struct {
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

// RedisSample is a compact snapshot of non-sensitive Redis INFO values.
type RedisSample struct {
	TargetID         int64
	TargetName       string
	SampledAt        time.Time
	UsedMemory       int64
	MaxMemory        int64
	ConnectedClients int64
	KeyCount         int64
	UptimeSeconds    int64
}

// Percent is the share of maxmemory in use, rounded down like the alerts'
// thresholds, and at most 100. It is 0 without a limit.
func (p RedisSample) Percent() int64 {
	if p.MaxMemory <= 0 {
		return 0
	}
	return min(100, p.UsedMemory*100/p.MaxMemory)
}

// RedisStatus pairs a target with its latest successful sample, when present.
type RedisStatus struct {
	Target RedisTarget
	Latest *RedisSample
}

func scanRedisTarget(row interface{ Scan(...any) error }) (RedisTarget, error) {
	var t RedisTarget
	var enabled, alerts, created, updated, checked sql.NullInt64
	err := row.Scan(&t.ID, &t.Name, &t.Endpoint, &enabled, &alerts, &created, &updated, &checked, &t.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		return RedisTarget{}, ErrNotFound
	}
	t.Enabled, t.AlertEnabled = enabled.Int64 != 0, alerts.Int64 != 0
	t.CreatedAt, t.UpdatedAt = fromNullMs(created), fromNullMs(updated)
	t.LastChecked = fromNullMs(checked)
	return t, err
}

const redisTargetColumns = `id, name, endpoint, enabled, alert_enabled, created_at, updated_at, last_checked_at, last_error`

// RedisTargets lists configured targets without decrypting their endpoints.
func (s *Store) RedisTargets(ctx context.Context) ([]RedisTarget, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+redisTargetColumns+` FROM redis_targets ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []RedisTarget
	for rows.Next() {
		t, err := scanRedisTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RedisStatuses loads all targets and their latest successful samples in one
// indexed query for the dashboard.
func (s *Store) RedisStatuses(ctx context.Context) ([]RedisStatus, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT t.id, t.name, t.endpoint, t.enabled, t.alert_enabled, t.created_at, t.updated_at,
		t.last_checked_at, t.last_error, s.sampled_at, s.used_memory, s.maxmemory, s.connected_clients, s.key_count, s.uptime_seconds
		FROM redis_targets t LEFT JOIN redis_samples s ON s.id = (
			SELECT id FROM redis_samples WHERE target_id = t.id ORDER BY sampled_at DESC, id DESC LIMIT 1
		) ORDER BY t.name COLLATE NOCASE, t.id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []RedisStatus
	for rows.Next() {
		var item RedisStatus
		var enabled, alerts, created, updated, checked, sampled sql.NullInt64
		var used, maxMem, clients, keys, uptime sql.NullInt64
		t := &item.Target
		if err := rows.Scan(&t.ID, &t.Name, &t.Endpoint, &enabled, &alerts, &created, &updated, &checked, &t.LastError,
			&sampled, &used, &maxMem, &clients, &keys, &uptime); err != nil {
			return nil, err
		}
		t.Enabled, t.AlertEnabled = enabled.Int64 != 0, alerts.Int64 != 0
		t.CreatedAt, t.UpdatedAt, t.LastChecked = fromNullMs(created), fromNullMs(updated), fromNullMs(checked)
		if sampled.Valid {
			item.Latest = &RedisSample{TargetID: t.ID, TargetName: t.Name, SampledAt: fromMs(sampled.Int64), UsedMemory: used.Int64,
				MaxMemory: maxMem.Int64, ConnectedClients: clients.Int64, KeyCount: keys.Int64, UptimeSeconds: uptime.Int64}
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// RedisTarget returns one target, including its sealed endpoint for the poller.
func (s *Store) RedisTarget(ctx context.Context, id int64) (RedisTarget, error) {
	return scanRedisTarget(s.reader.QueryRowContext(ctx, `SELECT `+redisTargetColumns+` FROM redis_targets WHERE id = ?`, id))
}

// SaveRedisTarget inserts or updates a target. An empty endpoint preserves the
// existing sealed endpoint on update.
func (s *Store) SaveRedisTarget(ctx context.Context, t RedisTarget) (int64, error) {
	now := s.nowMs()
	if t.ID == 0 {
		res, err := s.writer.ExecContext(ctx, `INSERT INTO redis_targets (name, endpoint, enabled, alert_enabled, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)`, t.Name, t.Endpoint, t.Enabled, t.AlertEnabled, now, now)
		if err != nil {
			if isUniqueViolation(err) {
				return 0, ErrConflict
			}
			return 0, err
		}
		return res.LastInsertId()
	}
	var (
		res sql.Result
		err error
	)
	if len(t.Endpoint) == 0 {
		res, err = s.writer.ExecContext(ctx, `UPDATE redis_targets SET name = ?, enabled = ?, alert_enabled = ?, updated_at = ? WHERE id = ?`, t.Name, t.Enabled, t.AlertEnabled, now, t.ID)
	} else {
		res, err = s.writer.ExecContext(ctx, `UPDATE redis_targets SET name = ?, endpoint = ?, enabled = ?, alert_enabled = ?, updated_at = ? WHERE id = ?`, t.Name, t.Endpoint, t.Enabled, t.AlertEnabled, now, t.ID)
	}
	if err != nil {
		if isUniqueViolation(err) {
			return 0, ErrConflict
		}
		return 0, err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if changed == 0 {
		return 0, ErrNotFound
	}
	return t.ID, nil
}

// DeleteRedisTarget removes its samples by cascade.
func (s *Store) DeleteRedisTarget(ctx context.Context, id int64) error {
	return s.execOne(ctx, `DELETE FROM redis_targets WHERE id = ?`, id)
}

// RecordRedisCheck stores the latest connection result. A successful check
// also inserts one sample; a failed check never destroys chart history.
func (s *Store) RecordRedisCheck(ctx context.Context, sample RedisSample, checkErr string) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.nowMs()
	if checkErr == "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO redis_samples
			(target_id, sampled_at, used_memory, maxmemory, connected_clients, key_count, uptime_seconds)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, sample.TargetID, sample.SampledAt.UTC().UnixMilli(), sample.UsedMemory,
			sample.MaxMemory, sample.ConnectedClients, sample.KeyCount, sample.UptimeSeconds); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE redis_targets SET last_checked_at = ?, last_error = ? WHERE id = ?`, now, checkErr, sample.TargetID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// LatestRedisSample returns the latest successful sample for a target.
func (s *Store) LatestRedisSample(ctx context.Context, targetID int64) (RedisSample, error) {
	var p RedisSample
	var at int64
	err := s.reader.QueryRowContext(ctx, `SELECT target_id, name, sampled_at, used_memory, maxmemory, connected_clients, key_count, uptime_seconds
		FROM redis_samples JOIN redis_targets ON redis_targets.id = target_id WHERE target_id = ? ORDER BY redis_samples.sampled_at DESC, redis_samples.id DESC LIMIT 1`, targetID).
		Scan(&p.TargetID, &p.TargetName, &at, &p.UsedMemory, &p.MaxMemory, &p.ConnectedClients, &p.KeyCount, &p.UptimeSeconds)
	if errors.Is(err, sql.ErrNoRows) {
		return RedisSample{}, ErrNotFound
	}
	p.SampledAt = fromMs(at)
	return p, err
}

// RedisSamples returns a target's newest samples, the latest first.
func (s *Store) RedisSamples(ctx context.Context, targetID int64, limit int) ([]RedisSample, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT sampled_at, used_memory, maxmemory, connected_clients, key_count, uptime_seconds
		FROM redis_samples WHERE target_id = ? ORDER BY sampled_at DESC, id DESC LIMIT ?`, targetID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []RedisSample
	for rows.Next() {
		p := RedisSample{TargetID: targetID}
		var at int64
		if err := rows.Scan(&at, &p.UsedMemory, &p.MaxMemory, &p.ConnectedClients, &p.KeyCount, &p.UptimeSeconds); err != nil {
			return nil, err
		}
		p.SampledAt = fromMs(at)
		out = append(out, p)
	}
	return out, rows.Err()
}

// RedisWindow is a time range of samples: Steps steps, the current one last.
type RedisWindow struct {
	Step  time.Duration
	Steps int
}

func (w RedisWindow) from(now time.Time) time.Time {
	return now.UTC().Truncate(w.Step).Add(-time.Duration(w.Steps-1) * w.Step)
}

// RedisPoint is the highest of each figure in one step of a window.
type RedisPoint struct {
	At         time.Time
	Checks     int64 // successful ones; without any, the figures are 0
	UsedMemory int64
	MaxMemory  int64
	Percent    int64 // of maxmemory, like RedisSample.Percent
	Clients    int64
	Keys       int64
}

// RedisTrends returns every step of a window, oldest first, for one target or,
// with ID 0, for all. Targets without a sample in the window are absent.
func (s *Store) RedisTrends(ctx context.Context, w RedisWindow, targetID int64) (map[int64][]RedisPoint, error) {
	from, step := w.from(s.now()), w.Step.Milliseconds()
	rows, err := s.reader.QueryContext(ctx, `SELECT p.target_id, (p.sampled_at - ?1) / ?2 AS step, COUNT(*), MAX(p.used_memory), MAX(p.maxmemory),
		       MAX(CASE WHEN p.maxmemory > 0 THEN MIN(100, p.used_memory * 100 / p.maxmemory) ELSE 0 END), MAX(p.connected_clients), MAX(p.key_count)
		  FROM redis_targets t JOIN redis_samples p ON p.target_id = t.id AND p.sampled_at >= ?1
		 WHERE ?3 = 0 OR t.id = ?3
		 GROUP BY 1, 2`, from.UnixMilli(), step, targetID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64][]RedisPoint{}
	for rows.Next() {
		var (
			target int64
			i      int
			p      RedisPoint
		)
		if err := rows.Scan(&target, &i, &p.Checks, &p.UsedMemory, &p.MaxMemory, &p.Percent, &p.Clients, &p.Keys); err != nil {
			return nil, err
		}
		if i >= w.Steps { // the clock was set back
			continue
		}
		points := out[target]
		if points == nil {
			points = make([]RedisPoint, w.Steps)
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

// SetRedisTargetEnabled toggles polling without deleting its history.
func (s *Store) SetRedisTargetEnabled(ctx context.Context, id int64, enabled bool) error {
	res, err := s.writer.ExecContext(ctx, `UPDATE redis_targets SET enabled = ?, updated_at = ? WHERE id = ?`, enabled, s.nowMs(), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// NormalizeRedisName trims and bounds a user-supplied display name.
func NormalizeRedisName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || len([]rune(name)) > 100 {
		return "", errors.New("name is required and must be at most 100 characters")
	}
	return name, nil
}
