package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Queries: the database queries the monitored apps run (P4). The SDK groups
// them by shape, the statement with its values taken out, and sends totals
// per shape and hour, and per connection and minute. So the cost here follows
// the number of shapes, never the traffic. A shape's text is stored once
// (app_query_shapes); its daily rows only hold counters.

// What a query ran in.
const (
	QueryInRequest = "request"
	QueryInJob     = "job"
	QueryInCommand = "command"
)

// QuerySourceKinds lists every kind, for validation.
var QuerySourceKinds = []string{QueryInRequest, QueryInJob, QueryInCommand}

// Why a query was kept as an example.
const (
	QuerySlow     = "slow"
	QueryRepeated = "repeated" // many times in one request, job or command
)

// QueryKinds lists every kind, for validation and filters.
var QueryKinds = []string{QuerySlow, QueryRepeated}

// What bounds the stored rows, whatever the apps send.
const (
	// QueryOther is the shape, connection or source of what is past its cap.
	QueryOther = "(other)"

	// Distinct names kept per project and day.
	QueryShapeCap      = 1000
	QueryConnectionCap = 20
	QuerySourceCap     = 1000

	// Examples kept a day, of each kind.
	QueryShapeSampleCap   = 5
	QueryProjectSampleCap = 500
)

// QueryBucketBounds are the upper bounds, in microseconds, of the duration
// buckets (d0..d12); a last one (d13) holds everything slower. They are finer
// than JobBucketBounds, whose first bucket would hold nearly every query. The
// SDK fills them (QueryMonitor), so changing them needs a new API field.
var QueryBucketBounds = [...]int64{500, 1000, 2500, 5000, 10_000, 25_000, 50_000, 100_000, 250_000, 500_000, 1_000_000, 2_500_000, 10_000_000}

const (
	queryBuckets = len(QueryBucketBounds) + 1
	// queryOver100ms is the first bucket of queries slower than 100 ms.
	queryOver100ms = 8
)

// QueryCounts are the counters shared by the query tables.
type QueryCounts struct {
	Queries int64
	TotalUs int64
	MaxUs   int64
	D       [queryBuckets]int64 // per duration bucket, see QueryBucketBounds
}

// AvgUs is the mean duration.
func (c QueryCounts) AvgUs() int64 {
	if c.Queries == 0 {
		return 0
	}
	return c.TotalUs / c.Queries
}

// P95Us is the approximate 95th percentile duration (see QueryBucketBounds).
func (c QueryCounts) P95Us() int64 {
	return percentileOf(QueryBucketBounds[:], c.D[:], c.Queries, 95, c.MaxUs)
}

// Over100ms counts the queries slower than 100 ms.
func (c QueryCounts) Over100ms() int64 {
	var n int64
	for _, d := range c.D[queryOver100ms:] {
		n += d
	}
	return n
}

// Over100msPercent is their share, to one decimal.
func (c QueryCounts) Over100msPercent() float64 { return percent1(c.Over100ms(), c.Queries) }

func (c *QueryCounts) add(o QueryCounts) {
	c.Queries += o.Queries
	c.TotalUs += o.TotalUs
	c.MaxUs = max(c.MaxUs, o.MaxUs)
	for i, n := range o.D {
		c.D[i] += n
	}
}

func (c QueryCounts) args() []any {
	args := []any{c.Queries, c.TotalUs, c.MaxUs}
	for _, n := range c.D {
		args = append(args, n)
	}
	return args
}

// NewQueryCount totals one shape's queries on one connection in one hour.
type NewQueryCount struct {
	QueryCounts
	Repeated   int64 // requests, jobs and commands that ran it many times
	MaxRepeats int64 // the most times one of those ran it

	Environment string
	Connection  string
	SQL         string // without values; QueryOther past the SDK's own cap
	At          time.Time
}

// NewQueryMinute totals every query on one connection in one minute.
type NewQueryMinute struct {
	QueryCounts
	Environment string
	Connection  string
	At          time.Time
}

// QuerySource names what ran a query. Zero when that isn't known.
type QuerySource struct {
	Kind string // one of QuerySourceKinds; empty for QueryOther
	Name string // "GET /bookings/{id}", a job class or a command
}

// QuerySourceCounts are what one source's runs needed.
type QuerySourceCounts struct {
	Runs       int64 // those that ran at least one query
	Queries    int64
	TotalUs    int64
	MaxQueries int64 // the most in one run
}

// PerRun is the average number of queries in one run, to one decimal.
func (c QuerySourceCounts) PerRun() float64 {
	if c.Runs == 0 {
		return 0
	}
	return float64((c.Queries*10+c.Runs/2)/c.Runs) / 10
}

// UsPerRun is the average time one run spent in the database.
func (c QuerySourceCounts) UsPerRun() int64 {
	if c.Runs == 0 {
		return 0
	}
	return c.TotalUs / c.Runs
}

// NewQuerySource totals one source's runs in one hour.
type NewQuerySource struct {
	QuerySource
	QuerySourceCounts
	Environment string
	At          time.Time
}

// NewQuerySample is one query kept as an example.
type NewQuerySample struct {
	Environment   string
	Release       string
	Connection    string
	SQL           string
	Kind          string
	DurationUs    int64  // of all its repeats together
	Times         int64  // how often it ran in its source; 1 for a slow query
	Origin        string // where in the app: app/Models/User.php:42
	Source        QuerySource
	CorrelationID string
	At            time.Time
}

// queryUpsert adds counters to a table with the given primary key. max_
// columns keep the highest value, the others add up.
func queryUpsert(table, key string, cols ...string) string {
	sets := make([]string, len(cols))
	for i, c := range cols {
		if strings.HasPrefix(c, "max_") {
			sets[i] = c + " = MAX(" + c + ", excluded." + c + ")"
		} else {
			sets[i] = c + " = " + c + " + excluded." + c
		}
	}
	n := strings.Count(key, ",") + len(cols)
	return `INSERT INTO ` + table + ` (` + key + `, ` + strings.Join(cols, ", ") + `) VALUES (?` + strings.Repeat(", ?", n) + `)
	        ON CONFLICT (` + key + `) DO UPDATE SET ` + strings.Join(sets, ", ")
}

// queryCountCols are QueryCounts' columns, in the order of args and dest.
var queryCountCols = func() []string {
	cols := []string{"queries", "total_us", "max_us"}
	for i := range queryBuckets {
		cols = append(cols, "d"+strconv.Itoa(i))
	}
	return cols
}()

var (
	queryShapeUpsert  = queryUpsert("app_query_daily_counts", "day, project_id, environment, shape_id, connection", append([]string{"repeated", "max_repeats"}, queryCountCols...)...)
	queryMinuteUpsert = queryUpsert("app_query_minute_totals", "minute, project_id, environment, connection", queryCountCols...)
	queryDayUpsert    = queryUpsert("app_query_daily_totals", "day, project_id, environment, connection", queryCountCols...)
	querySourceUpsert = queryUpsert("app_query_source_daily_counts", "day, project_id, environment, kind, name", "runs", "queries", "total_us", "max_queries")
)

// queryShapes finds or stores the shapes of one batch, up to QueryShapeCap
// per project and day. It reads each day's shapes at most once.
type queryShapes struct {
	tx        *sql.Tx
	projectID int64
	days      map[int64]map[string]int64 // shape IDs by hash
}

func queryHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:12])
}

func (q *queryShapes) load(ctx context.Context, day int64) (map[string]int64, error) {
	if known, ok := q.days[day]; ok {
		return known, nil
	}
	rows, err := q.tx.QueryContext(ctx, `SELECT hash, id FROM app_query_shapes WHERE project_id = ? AND seen_at >= ?`, q.projectID, day*dayMs)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	known := map[string]int64{}
	for rows.Next() {
		var (
			hash string
			id   int64
		)
		if err := rows.Scan(&hash, &id); err != nil {
			return nil, err
		}
		known[hash] = id
	}
	q.days[day] = known
	return known, rows.Err()
}

// resolve returns the ID of a shape, or of QueryOther past the cap.
func (q *queryShapes) resolve(ctx context.Context, day int64, text string) (int64, error) {
	known, err := q.load(ctx, day)
	if err != nil {
		return 0, fmt.Errorf("query shapes of day %d: %w", day, err)
	}
	hash, other := queryHash(text), queryHash(QueryOther)
	if id, ok := known[hash]; ok {
		return id, nil
	}
	n := len(known)
	if _, ok := known[other]; ok {
		n-- // (other) itself doesn't count against the cap
	}
	if n >= QueryShapeCap && hash != other {
		return q.resolve(ctx, day, QueryOther)
	}
	var id int64
	if err := q.tx.QueryRowContext(ctx,
		`INSERT INTO app_query_shapes (project_id, hash, sql, seen_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT (project_id, hash) DO UPDATE SET seen_at = MAX(seen_at, excluded.seen_at) RETURNING id`,
		q.projectID, hash, text, day*dayMs).Scan(&id); err != nil {
		return 0, fmt.Errorf("store query shape: %w", err)
	}
	known[hash] = id
	return id, nil
}

// ingestQueries adds a batch's totals to the tables per shape, connection
// and source, and keeps its examples, up to the daily caps.
func ingestQueries(ctx context.Context, tx *sql.Tx, projectID int64, b TelemetryBatch) error {
	if len(b.Queries)+len(b.QueryMinutes)+len(b.QuerySources)+len(b.QuerySamples) == 0 {
		return nil
	}
	shapes := &queryShapes{tx: tx, projectID: projectID, days: map[int64]map[string]int64{}}
	connections := newNameCap(tx, projectID,
		`SELECT DISTINCT connection FROM app_query_daily_totals WHERE day = ? AND project_id = ?`, QueryConnectionCap, QueryOther)

	// The whole app's day is added up from the shapes, in the order they
	// came, so each of its rows is written once.
	type dayKey struct {
		day             int64
		env, connection string
	}
	days := map[dayKey]*QueryCounts{}
	var order []dayKey
	if err := execEach(ctx, tx, queryShapeUpsert, b.Queries, func(c NewQueryCount) ([]any, error) {
		day := c.At.UnixMilli() / dayMs
		shape, err := shapes.resolve(ctx, day, c.SQL)
		if err != nil {
			return nil, err
		}
		connection, err := connections.resolve(ctx, day, c.Connection)
		if err != nil {
			return nil, err
		}
		k := dayKey{day, c.Environment, connection}
		if days[k] == nil {
			days[k] = &QueryCounts{}
			order = append(order, k)
		}
		days[k].add(c.QueryCounts)
		return append([]any{day, projectID, c.Environment, shape, connection, c.Repeated, c.MaxRepeats}, c.args()...), nil
	}); err != nil {
		return fmt.Errorf("query totals per shape: %w", err)
	}
	if err := execEach(ctx, tx, queryDayUpsert, order, func(k dayKey) ([]any, error) {
		return append([]any{k.day, projectID, k.env, k.connection}, days[k].args()...), nil
	}); err != nil {
		return fmt.Errorf("query totals per day: %w", err)
	}
	if err := execEach(ctx, tx, queryMinuteUpsert, b.QueryMinutes, func(c NewQueryMinute) ([]any, error) {
		at := c.At.UnixMilli()
		connection, err := connections.resolve(ctx, at/dayMs, c.Connection)
		if err != nil {
			return nil, err
		}
		return append([]any{at - at%time.Minute.Milliseconds(), projectID, c.Environment, connection}, c.args()...), nil
	}); err != nil {
		return fmt.Errorf("query totals per minute: %w", err)
	}
	sources := newNameCap(tx, projectID,
		`SELECT DISTINCT kind || ' ' || name FROM app_query_source_daily_counts WHERE day = ? AND project_id = ? AND kind != ''`, QuerySourceCap, QueryOther)
	if err := execEach(ctx, tx, querySourceUpsert, b.QuerySources, func(c NewQuerySource) ([]any, error) {
		day, source := c.At.UnixMilli()/dayMs, c.QuerySource
		if source.Kind != "" {
			name, err := sources.resolve(ctx, day, source.Kind+" "+source.Name)
			if err != nil {
				return nil, err
			}
			if name == QueryOther {
				source = QuerySource{Name: QueryOther}
			}
		}
		return []any{day, projectID, c.Environment, source.Kind, source.Name, c.Runs, c.Queries, c.TotalUs, c.MaxQueries}, nil
	}); err != nil {
		return fmt.Errorf("query totals per source: %w", err)
	}
	return ingestQuerySamples(ctx, tx, projectID, shapes, connections, b.QuerySamples)
}

// execEach runs one prepared statement for every item.
func execEach[T any](ctx context.Context, tx *sql.Tx, query string, items []T, args func(T) ([]any, error)) error {
	if len(items) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, it := range items {
		a, err := args(it)
		if err != nil {
			return err
		}
		if _, err := stmt.ExecContext(ctx, a...); err != nil {
			return err
		}
	}
	return nil
}

func ingestQuerySamples(ctx context.Context, tx *sql.Tx, projectID int64, shapes *queryShapes, connections *nameCap, samples []NewQuerySample) error {
	type capKey struct {
		day, shape int64 // no shape for the whole project
		kind       string
	}
	kept := map[capKey]int{}
	// full reports whether a day has its share of examples.
	full := func(k capKey, limit int, query string, args ...any) (bool, error) {
		n, ok := kept[k]
		if !ok {
			if err := tx.QueryRowContext(ctx, query, append(args, k.day*dayMs, (k.day+1)*dayMs)...).Scan(&n); err != nil {
				return false, fmt.Errorf("count example queries: %w", err)
			}
			kept[k] = n
		}
		return n >= limit, nil
	}
	for _, s := range samples {
		at := s.At.UnixMilli()
		day := at / dayMs
		ofProject := capKey{day: day, kind: s.Kind}
		if done, err := full(ofProject, QueryProjectSampleCap,
			`SELECT COUNT(*) FROM app_query_samples WHERE project_id = ? AND kind = ? AND occurred_at >= ? AND occurred_at < ?`, projectID, s.Kind); err != nil {
			return err
		} else if done {
			continue
		}
		shape, err := shapes.resolve(ctx, day, s.SQL)
		if err != nil {
			return err
		}
		ofShape := capKey{day, shape, s.Kind}
		if done, err := full(ofShape, QueryShapeSampleCap,
			`SELECT COUNT(*) FROM app_query_samples WHERE shape_id = ? AND +kind = ? AND occurred_at >= ? AND occurred_at < ?`, shape, s.Kind); err != nil {
			return err
		} else if done {
			continue
		}
		connection, err := connections.resolve(ctx, day, s.Connection)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO app_query_samples (project_id, environment, release, shape_id, connection, kind, duration_us, times, origin, source_kind, source, correlation_id, occurred_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			projectID, s.Environment, nullString(s.Release), shape, connection, s.Kind, s.DurationUs, s.Times, nullString(s.Origin),
			s.Source.Kind, s.Source.Name, nullString(s.CorrelationID), at); err != nil {
			return fmt.Errorf("insert example query: %w", err)
		}
		if s.Origin != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE app_query_shapes SET origin = ? WHERE id = ? AND origin IS NOT ?`, s.Origin, shape, s.Origin); err != nil {
				return fmt.Errorf("query origin: %w", err)
			}
		}
		kept[ofProject]++
		kept[ofShape]++
	}
	return nil
}
