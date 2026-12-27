package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Cache telemetry: counters per day, project, environment, store and key
// pattern. Never a row per operation.

// CacheKeyCap bounds the distinct (store, key) pairs kept per project and
// day. Past it, new patterns are counted under CacheOtherKey, so an app that
// leaks IDs into its key patterns can't grow the table without limit.
const (
	CacheKeyCap   = 1000
	CacheOtherKey = "(other)"
)

// NewCacheCount is what one app did with one key pattern since its last
// flush.
type NewCacheCount struct {
	Environment string
	Store       string
	Key         string
	Hits        int64
	Misses      int64
	Writes      int64
	Deletes     int64
	Failures    int64
	At          time.Time
}

func ingestCache(ctx context.Context, tx *sql.Tx, projectID int64, c NewCacheCount) error {
	at := c.At.UnixMilli()
	day := at / dayMs
	key := c.Key
	var exists int
	err := tx.QueryRowContext(ctx,
		`SELECT 1 FROM app_cache_daily_counts WHERE day = ? AND project_id = ? AND environment = ? AND store = ? AND key = ?`,
		day, projectID, c.Environment, c.Store, key).Scan(&exists)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var n int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM app_cache_daily_counts WHERE day = ? AND project_id = ?`, day, projectID).Scan(&n); err != nil {
			return err
		}
		if n >= CacheKeyCap {
			key = CacheOtherKey
		}
	case err != nil:
		return err
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO app_cache_daily_counts (day, project_id, environment, store, key, hits, misses, writes, deletes, failures, last_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (day, project_id, environment, store, key) DO UPDATE SET
		   hits = hits + excluded.hits, misses = misses + excluded.misses, writes = writes + excluded.writes,
		   deletes = deletes + excluded.deletes, failures = failures + excluded.failures,
		   last_at = MAX(last_at, excluded.last_at)`,
		day, projectID, c.Environment, c.Store, key, c.Hits, c.Misses, c.Writes, c.Deletes, c.Failures, at)
	return err
}

// CacheTotals counts cache operations.
type CacheTotals struct {
	Hits     int64
	Misses   int64
	Writes   int64
	Deletes  int64
	Failures int64
}

// Reads is hits plus misses.
func (c CacheTotals) Reads() int64 { return c.Hits + c.Misses }

// HitPercent is hits as a percentage of reads, to one decimal.
func (c CacheTotals) HitPercent() float64 { return percent1(c.Hits, c.Reads()) }

// Operations is every counted operation.
func (c CacheTotals) Operations() int64 { return c.Reads() + c.Writes + c.Deletes + c.Failures }

func (c *CacheTotals) add(o CacheTotals) {
	c.Hits += o.Hits
	c.Misses += o.Misses
	c.Writes += o.Writes
	c.Deletes += o.Deletes
	c.Failures += o.Failures
}

func (c *CacheTotals) dest() []any {
	return []any{&c.Hits, &c.Misses, &c.Writes, &c.Deletes, &c.Failures}
}

const cacheSums = `SUM(hits), SUM(misses), SUM(writes), SUM(deletes), SUM(failures)`

// CacheDay is one day of a trend.
type CacheDay struct {
	Day time.Time
	CacheTotals
}

// CacheOverview totals the last `days` days, and each of them, oldest first.
func (s *Store) CacheOverview(ctx context.Context, sc TelemetryScope, days int) (CacheTotals, []CacheDay, error) {
	first := s.firstDay(days)
	var total CacheTotals
	trend := make([]CacheDay, days)
	for i := range trend {
		trend[i].Day = fromMs((first + int64(i)) * dayMs)
	}
	where, args := sc.where("day", first)
	rows, err := s.reader.QueryContext(ctx, `SELECT day, `+cacheSums+` FROM app_cache_daily_counts`+where+` GROUP BY day`, args...) //nolint:gosec // G202: built from constants
	if err != nil {
		return total, nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			day int64
			t   CacheTotals
		)
		if err := rows.Scan(append([]any{&day}, t.dest()...)...); err != nil {
			return total, nil, err
		}
		// An app whose clock is ahead can report tomorrow. It counts as today.
		trend[min(day-first, int64(days)-1)].add(t)
		total.add(t)
	}
	return total, trend, rows.Err()
}

// CacheStat is one store and key pattern over a window.
type CacheStat struct {
	CacheTotals
	Store  string
	Key    string
	LastAt time.Time
}

// The columns of the cache table that no other table has.
const (
	SortKey     StatsSort = "key"
	SortHitRate StatsSort = "hit_rate"
	SortHits    StatsSort = "hits"
	SortMisses  StatsSort = "misses"
	SortWrites  StatsSort = "writes"
	SortDeletes StatsSort = "deletes"
)

const cacheOperations = `SUM(hits + misses + writes + deletes + failures)`

var cacheOrders = map[StatsSort]string{
	SortKey: `LOWER(key)`,
	// Patterns that were never read have no hit rate: they come last either way.
	SortHitRate: `SUM(hits + misses) = 0, SUM(hits) * 1.0 / SUM(hits + misses)`,
	SortHits:    `SUM(hits)`,
	SortMisses:  `SUM(misses)`,
	SortWrites:  `SUM(writes)`,
	SortDeletes: `SUM(deletes)`,
	SortFailing: `SUM(failures)`,
	SortLastRun: `MAX(last_at)`,
}

// CacheStats lists key patterns over the last `days` days, by default the
// ones with the most failed writes first and then the busiest, and how many
// matched in all. name limits them to one cache store unless it is empty; the
// search matches part of a pattern or store name.
func (s *Store) CacheStats(ctx context.Context, sc TelemetryScope, days int, name string, q StatsQuery) ([]CacheStat, int, error) {
	where, args := sc.where("day", s.firstDay(days))
	if name != "" {
		where += ` AND store = ?`
		args = append(args, name)
	}
	match, args := q.search(args, "key", "store")
	args = append(args, q.Limit, q.Offset)
	const statsSelect = `SELECT COUNT(*) OVER (), store, key, MAX(last_at), ` + cacheSums + ` FROM app_cache_daily_counts`
	query := statsSelect + where + match + //nolint:gosec // G202: built from constants
		` GROUP BY store, key ORDER BY ` + q.order(cacheOrders, SortFailing) + `, ` + cacheOperations + ` DESC, store, key LIMIT ? OFFSET ?`
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var (
		out   []CacheStat
		total int
	)
	for rows.Next() {
		var (
			c  CacheStat
			at int64
		)
		if err := rows.Scan(append([]any{&total, &c.Store, &c.Key, &at}, c.dest()...)...); err != nil {
			return nil, 0, err
		}
		c.LastAt = fromMs(at)
		out = append(out, c)
	}
	return out, total, rows.Err()
}

// CacheStoreStat totals one cache store over a window.
type CacheStoreStat struct {
	CacheTotals
	Store string
	Keys  int64
}

// CacheStores totals each store over the last `days` days, busiest first.
func (s *Store) CacheStores(ctx context.Context, sc TelemetryScope, days int) ([]CacheStoreStat, error) {
	where, args := sc.where("day", s.firstDay(days))
	query := `SELECT store, COUNT(DISTINCT key), ` + cacheSums + ` FROM app_cache_daily_counts` + where + ` GROUP BY store ORDER BY ` + cacheOperations + ` DESC, store LIMIT 20` //nolint:gosec // G202: built from constants
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CacheStoreStat
	for rows.Next() {
		var c CacheStoreStat
		if err := rows.Scan(append([]any{&c.Store, &c.Keys}, c.dest()...)...); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
