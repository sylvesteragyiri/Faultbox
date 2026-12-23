package testutil

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // the driver, for direct inserts

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// SeedOctane fills in what an app with busy workers leaves behind: a memory
// sample per worker every 30 seconds, and hourly counts and stuck requests
// over days. It writes directly, which is much faster than one report per
// minute.
func SeedOctane(ctx context.Context, st *store.Store, projectID int64, workers int, samples time.Duration, days int) error {
	db, err := sql.Open("sqlite", st.Path()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	now := time.Now().UnixMilli()
	for _, q := range []struct {
		query string
		args  []any
	}{
		{`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		  INSERT INTO octane_workers (project_id, environment, host, uuid, state, started_at, active_at, reported_at, requests, streams, memory)
		  SELECT ?, 'production', 'web-1', printf('01900000-0000-7000-8000-%012d', i), CASE i % 3 WHEN 0 THEN 'busy' ELSE 'idle' END, ?, ?, ?, 50000, 0, 40000000 FROM n`,
			[]any{workers, projectID, now - samples.Milliseconds(), now, now}},
		{`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		  INSERT INTO octane_samples (worker_id, sampled_at, memory, requests)
		  SELECT w.id, ? - i * 30000, 40000000 + (i * 7919) % 1000000, 50000 - i FROM octane_workers w, n`,
			[]any{int(samples / (30 * time.Second)), now}},
		{`INSERT INTO octane_hosts (project_id, environment, host, reported_at, busy, total) VALUES (?, 'production', 'web-1', ?, 10, ?)`,
			[]any{projectID, now, workers}},
		{`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < ?), h(j) AS (SELECT 1 UNION ALL SELECT j + 1 FROM h WHERE j < 4)
		  INSERT INTO octane_hourly_counts (hour, project_id, environment, host, max_busy, max_workers, saturated, starts, stops, crashes, stuck, max_memory)
		  SELECT ? - i * 3600000, ?, 'production', printf('web-%d', j), i % 32, 32, i % 5, 3, 2, 1, 4, 50000000 FROM n, h`,
			[]any{days*24 - 1, now - now%3_600_000, projectID}},
		{`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		  INSERT INTO octane_requests (project_id, environment, host, uuid, worker_uuid, method, route, stream, stuck, ended, started_at, duration_ms, reported_at)
		  SELECT ?, 'production', 'web-1', printf('01900000-0000-7000-9000-%012d', i), '01900000-0000-7000-8000-000000000001', 'GET', '/orders/{order}', i % 2, 1, 'completed', ? - i * 250000, 40000, ? - i * 250000 FROM n`,
			[]any{days * 345, projectID, now, now}},
	} {
		if _, err := db.ExecContext(ctx, q.query, q.args...); err != nil {
			return fmt.Errorf("seed Octane data: %w", err)
		}
	}
	return nil
}
