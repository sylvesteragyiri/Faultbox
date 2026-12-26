package testutil

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// SeedQueueSizes fills in a report a minute from each of a project's queues.
// It writes directly, which is much faster than going through ingestion.
func SeedQueueSizes(ctx context.Context, st *store.Store, projectID int64, queues int, span time.Duration) error {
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
		  INSERT INTO app_queues (project_id, environment, connection, queue, sampled_at, reported_at, pending, delayed, reserved, oldest_wait_ms)
		  SELECT ?, 'production', 'redis', printf('queue-%d', i), ?, ?, i, 0, 0, i * 1000 FROM n`,
			[]any{queues, projectID, now, now}},
		{`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		  INSERT INTO app_queue_samples (queue_id, minute, pending, oldest_wait_ms)
		  SELECT q.id, ? - i * 60000, (i * 7919) % 500, i * 10 FROM app_queues q, n`,
			[]any{int(span/time.Minute) - 1, now - now%60_000}},
	} {
		if _, err := db.ExecContext(ctx, q.query, q.args...); err != nil {
			return fmt.Errorf("seed queue sizes: %w", err)
		}
	}
	return nil
}
