package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What the Queries pages read. The charts and connections come from the
// totals per connection: per minute for the last hour and day, per day for
// longer ranges. Shapes and sources only have a row per day. The windows are
// the Requests page's (RequestWindow).

// QueryPoint is one step of a trend.
type QueryPoint struct {
	QueryCounts
	At time.Time
}

// QueryConnection totals one database connection over a window.
type QueryConnection struct {
	QueryCounts
	Name string
}

// queryCountsSelect sums every counter, in QueryCounts.dest order.
var queryCountsSelect = func() string {
	cols := make([]string, len(queryCountCols))
	for i, c := range queryCountCols {
		cols[i] = "SUM(" + c + ")"
		if strings.HasPrefix(c, "max_") {
			cols[i] = "MAX(" + c + ")"
		}
	}
	return strings.Join(cols, ", ")
}()

func (c *QueryCounts) dest() []any {
	d := []any{&c.Queries, &c.TotalUs, &c.MaxUs}
	for i := range c.D {
		d = append(d, &c.D[i])
	}
	return d
}

func (s *Store) queryOverviewQuery(sc TelemetryScope, w RequestWindow, shape int64) (string, []any) {
	from := w.From(s.now()).UnixMilli()
	table, column, first, step := "app_query_daily_totals", "day", from/dayMs, "day"
	switch {
	case shape > 0:
		table = "app_query_daily_counts"
	case w.Recent > 0:
		table, column, first = "app_query_minute_totals", "minute", from
		step = "minute - minute % " + strconv.FormatInt(w.Step().Milliseconds(), 10)
	}
	where, args := sc.where(column, first)
	if shape > 0 {
		where += ` AND shape_id = ?`
		args = append(args, shape)
	}
	return `SELECT ` + step + `, connection, ` + queryCountsSelect + ` FROM ` + table + where + ` GROUP BY 1, 2`, args
}

// QueryOverview totals a window, its trend, oldest first, and its
// connections, the one with the most time first. A shape above 0 limits it to
// that shape, whose window must be a range of days. A connection limits the
// total and the trend; the list still has every connection, to choose from.
func (s *Store) QueryOverview(ctx context.Context, sc TelemetryScope, w RequestWindow, shape int64, connection string) (QueryCounts, []QueryPoint, []QueryConnection, error) {
	var sum QueryCounts
	from, step := w.From(s.now()), w.Step()
	query, args := s.queryOverviewQuery(sc, w, shape)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return sum, nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	trend := make([]QueryPoint, w.steps())
	for i := range trend {
		trend[i].At = from.Add(time.Duration(i) * step)
	}
	var connections []QueryConnection
	for rows.Next() {
		var (
			at   int64
			name string
			c    QueryCounts
		)
		if err := rows.Scan(append([]any{&at, &name}, c.dest()...)...); err != nil {
			return sum, nil, nil, err
		}
		if w.Recent == 0 {
			at *= dayMs
		}
		// An app whose clock is ahead can report a step that hasn't started.
		i := min((at-from.UnixMilli())/step.Milliseconds(), int64(len(trend)-1))
		if i < 0 {
			continue
		}
		if connection == "" || connection == name {
			trend[i].add(c)
			sum.add(c)
		}
		j := slices.IndexFunc(connections, func(q QueryConnection) bool { return q.Name == name })
		if j < 0 {
			j = len(connections)
			connections = append(connections, QueryConnection{Name: name})
		}
		connections[j].add(c)
	}
	slices.SortStableFunc(connections, func(a, b QueryConnection) int {
		return cmp.Or(cmp.Compare(b.TotalUs, a.TotalUs), cmp.Compare(a.Name, b.Name))
	})
	return sum, trend, connections, rows.Err()
}

// ExplainQueryOverview returns SQLite's query plan, for tests.
func (s *Store) ExplainQueryOverview(ctx context.Context, sc TelemetryScope, w RequestWindow, shape int64) ([]string, error) {
	query, args := s.queryOverviewQuery(sc, w, shape)
	return s.explain(ctx, query, args...)
}

// The columns the two tables can be ordered by.
const (
	SortQuery      StatsSort = "query"
	SortConnection StatsSort = "connection"
	SortCalls      StatsSort = "calls"
	SortTotal      StatsSort = "total" // time in all
	SortAverage    StatsSort = "avg"
	SortP95        StatsSort = "p95"

	SortSource     StatsSort = "source"
	SortPerRun     StatsSort = "per_run" // queries in an average run
	SortMost       StatsSort = "most"    // queries in one run
	SortTimePerRun StatsSort = "run_time"
	SortRuns       StatsSort = "runs"
)

// QueryList narrows and orders the queries table and the one of what ran them.
type QueryList struct {
	StatsQuery        // the default order is SortTotal, or SortPerRun for sources
	Asc        bool   // the lowest first
	Connection string // only this one; not for sources, which aren't stored by connection
	Repeated   bool   // only what was repeated many times in one run, likewise
}

// order is an ORDER BY of one of the expressions, or of the fallback's.
func (q QueryList) order(by map[StatsSort]string, fallback StatsSort) string {
	expr, ok := by[q.Sort]
	if !ok {
		expr = by[fallback]
	}
	if q.Asc {
		return expr + " ASC"
	}
	return expr + " DESC"
}

// queryP95 is QueryCounts.P95Us in SQL, to order by.
var queryP95 = func() string {
	seen, whens := "", ""
	for i, bound := range QueryBucketBounds {
		if i > 0 {
			seen += " + "
		}
		seen += "SUM(d" + strconv.Itoa(i) + ")"
		whens += " WHEN " + seen + " >= (SUM(queries) * 95 + 99) / 100 THEN MIN(" + strconv.FormatInt(bound, 10) + ", MAX(max_us))"
	}
	return "CASE" + whens + " ELSE MAX(max_us) END"
}()

var queryShapeOrders = map[StatsSort]string{
	SortQuery:      `(SELECT LOWER(q.sql) FROM app_query_shapes q WHERE q.id = shape_id)`,
	SortConnection: `MIN(connection)`,
	SortCalls:      `SUM(queries)`,
	SortTotal:      `SUM(total_us)`,
	SortAverage:    `SUM(total_us) / MAX(SUM(queries), 1)`,
	SortP95:        queryP95,
}

var querySourceOrders = map[StatsSort]string{
	SortSource:     `LOWER(name)`,
	SortPerRun:     `SUM(queries) * 1.0 / SUM(runs)`,
	SortMost:       `MAX(max_queries)`,
	SortTimePerRun: `SUM(total_us) / SUM(runs)`,
	SortTotal:      `SUM(total_us)`,
	SortRuns:       `SUM(runs)`,
}

// QueryShape is one statement without its values.
type QueryShape struct {
	ID        int64
	ProjectID int64
	SQL       string
	Origin    string // where in the app its latest example came from, if any
}

// QueryShapeStat is one shape over a window.
type QueryShapeStat struct {
	QueryShape
	QueryCounts
	Connections string // comma-separated
	Repeated    int64  // runs that repeated it many times
	MaxRepeats  int64  // the most times in one of them
}

// QueryShapes lists the shapes of a window's days, by default the ones that
// took the most time first, and how many matched in all.
func (s *Store) QueryShapes(ctx context.Context, sc TelemetryScope, w RequestWindow, q QueryList) ([]QueryShapeStat, int, error) {
	query, args := s.queryShapesQuery(sc, w, q)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var (
		out   []QueryShapeStat
		total int
	)
	for rows.Next() {
		var r QueryShapeStat
		if err := rows.Scan(append([]any{&total, &r.ID, &r.ProjectID, &r.SQL, &r.Origin, &r.Connections, &r.Repeated, &r.MaxRepeats}, r.dest()...)...); err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

func (s *Store) queryShapesQuery(sc TelemetryScope, w RequestWindow, q QueryList) (string, []any) {
	first := w.RoutesFrom(s.now()).UnixMilli() / dayMs
	where, scope := sc.where("day", first)
	match, args := q.search(slices.Clone(scope), "sql", "COALESCE(origin, '')")
	if match != "" {
		match = ` AND shape_id IN (SELECT id FROM app_query_shapes WHERE TRUE` + match + `)`
	}
	ranked := where + match
	if q.Connection != "" {
		ranked += ` AND connection = ?`
		args = append(args, q.Connection)
	}
	ranked += ` GROUP BY +shape_id`
	if q.Repeated {
		ranked += ` HAVING SUM(repeated) > 0`
	}
	// As in requestRoutesQuery: ranked by the few columns that takes, and only
	// the shapes shown have all their counters summed.
	args = append(append(args, q.Limit), scope...)
	c, _ := sc.whereOn("c.", "day", first)
	if q.Connection != "" {
		c += ` AND c.connection = ?`
		args = append(args, q.Connection)
	}
	return `WITH ranked AS (
	          SELECT COUNT(*) OVER () AS total, shape_id AS s, ROW_NUMBER() OVER (ORDER BY ` + q.order(queryShapeOrders, SortTotal) + `, shape_id) AS pos
	            FROM app_query_daily_counts` + ranked + `)
	        SELECT total, q.id, q.project_id, q.sql, COALESCE(q.origin, ''), GROUP_CONCAT(DISTINCT connection), SUM(repeated), MAX(max_repeats), ` + queryCountsSelect + `
	          FROM (SELECT * FROM ranked WHERE pos <= ?) CROSS JOIN app_query_daily_counts c INDEXED BY idx_app_query_daily_counts_shape
	          CROSS JOIN app_query_shapes q ON q.id = c.shape_id` +
		c + ` AND c.shape_id = s GROUP BY pos ORDER BY pos`, args
}

// ExplainQueryShapes returns SQLite's query plan, for tests.
func (s *Store) ExplainQueryShapes(ctx context.Context, sc TelemetryScope, w RequestWindow, q QueryList) ([]string, error) {
	query, args := s.queryShapesQuery(sc, w, q)
	return s.explain(ctx, query, args...)
}

// QueryShape finds one shape, or returns ErrNotFound.
func (s *Store) QueryShape(ctx context.Context, id int64) (QueryShape, error) {
	var q QueryShape
	err := s.reader.QueryRowContext(ctx, `SELECT id, project_id, sql, COALESCE(origin, '') FROM app_query_shapes WHERE id = ?`, id).
		Scan(&q.ID, &q.ProjectID, &q.SQL, &q.Origin)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return q, err
}

// QueryRepeats says how many runs repeated one shape many times over a
// window of days, and the most times one of them did.
func (s *Store) QueryRepeats(ctx context.Context, sc TelemetryScope, w RequestWindow, shape int64) (runs, most int64, err error) {
	where, args := sc.where("day", w.From(s.now()).UnixMilli()/dayMs)
	err = s.reader.QueryRowContext(ctx, `SELECT COALESCE(SUM(repeated), 0), COALESCE(MAX(max_repeats), 0) FROM app_query_daily_counts`+where+` AND shape_id = ?`,
		append(args, shape)...).Scan(&runs, &most)
	return runs, most, err
}

// QuerySourceStat is one source over a window.
type QuerySourceStat struct {
	QuerySource
	QuerySourceCounts
}

// QuerySources lists what ran queries on a window's days, by default the
// ones that need the most queries first, and how many matched in all.
func (s *Store) QuerySources(ctx context.Context, sc TelemetryScope, w RequestWindow, q QueryList) ([]QuerySourceStat, int, error) {
	query, args := s.querySourcesQuery(sc, w, q)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var (
		out   []QuerySourceStat
		total int
	)
	for rows.Next() {
		var r QuerySourceStat
		if err := rows.Scan(&total, &r.Kind, &r.Name, &r.Runs, &r.Queries, &r.TotalUs, &r.MaxQueries); err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

func (s *Store) querySourcesQuery(sc TelemetryScope, w RequestWindow, q QueryList) (string, []any) {
	where, args := sc.where("day", w.RoutesFrom(s.now()).UnixMilli()/dayMs)
	match, args := q.search(args, "name")
	// The unary pluses keep SQLite reading the window by day (see requestRoutesQuery).
	return `SELECT COUNT(*) OVER (), kind, name, SUM(runs), SUM(queries), SUM(total_us), MAX(max_queries)
	          FROM app_query_source_daily_counts` + where + match + `
	         GROUP BY +kind, +name ORDER BY ` + q.order(querySourceOrders, SortPerRun) + `, name LIMIT ?`, append(args, q.Limit)
}

// ExplainQuerySources returns SQLite's query plan, for tests.
func (s *Store) ExplainQuerySources(ctx context.Context, sc TelemetryScope, w RequestWindow, q QueryList) ([]string, error) {
	query, args := s.querySourcesQuery(sc, w, q)
	return s.explain(ctx, query, args...)
}

// ---- examples ----

// QuerySampleFilter selects one shape's examples.
type QuerySampleFilter struct {
	TelemetryScope
	Shape   int64
	Window  RequestWindow
	Kind    string // one of QueryKinds, or "" for any
	Page    int
	PerPage int
}

func (f *QuerySampleFilter) normalize() {
	if f.PerPage <= 0 || f.PerPage > 100 {
		f.PerPage = 25
	}
	f.Page = max(1, min(f.Page, MaxIssuePage))
}

// QuerySample is one stored example. Its SQL is left empty: it's the shape's.
type QuerySample struct {
	NewQuerySample
	ID int64
	// IssueID is the issue the same request or job reported, or 0.
	IssueID int64
}

// QuerySamplePage is one page of examples.
type QuerySamplePage struct {
	Samples []QuerySample
	Page    int
	PerPage int
	HasNext bool
}

func (s *Store) querySampleQuery(f QuerySampleFilter) (string, []any) {
	// The unary pluses keep SQLite on the shape's index, which is already in
	// time order, and the issue lookup on idx_events_correlation.
	where, args := ` WHERE s.shape_id = ? AND s.occurred_at >= ?`, []any{f.Shape, f.Window.From(s.now()).UnixMilli()}
	add := func(clause string, a any) { where += " AND " + clause; args = append(args, a) }
	if f.ProjectID > 0 {
		add("+s.project_id = ?", f.ProjectID)
	}
	if f.Environment != "" {
		add("s.environment = ?", f.Environment)
	}
	if f.Kind != "" {
		add("+s.kind = ?", f.Kind)
	}
	return `SELECT s.id, s.environment, COALESCE(s.release, ''), s.connection, s.kind, s.duration_us, s.times, COALESCE(s.origin, ''),
	               s.source_kind, s.source, COALESCE(s.correlation_id, ''), s.occurred_at,
	               (SELECT e.issue_id FROM events e
	                 WHERE e.correlation_id = s.correlation_id AND +e.project_id = s.project_id
	                 ORDER BY +e.occurred_at DESC LIMIT 1)
	          FROM app_query_samples s` + where + ` ORDER BY s.occurred_at DESC, s.id DESC LIMIT ? OFFSET ?`,
		append(args, f.PerPage+1, (f.Page-1)*f.PerPage)
}

// QuerySamples returns one page of a shape's examples, newest first.
func (s *Store) QuerySamples(ctx context.Context, f QuerySampleFilter) (QuerySamplePage, error) {
	f.normalize()
	query, args := s.querySampleQuery(f)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return QuerySamplePage{}, err
	}
	defer func() { _ = rows.Close() }()
	page := QuerySamplePage{Page: f.Page, PerPage: f.PerPage}
	for rows.Next() {
		var (
			r     QuerySample
			at    int64
			issue sql.NullInt64
		)
		if err := rows.Scan(&r.ID, &r.Environment, &r.Release, &r.Connection, &r.Kind, &r.DurationUs, &r.Times, &r.Origin,
			&r.Source.Kind, &r.Source.Name, &r.CorrelationID, &at, &issue); err != nil {
			return QuerySamplePage{}, err
		}
		r.At, r.IssueID = fromMs(at), issue.Int64
		page.Samples = append(page.Samples, r)
	}
	if err := rows.Err(); err != nil {
		return QuerySamplePage{}, err
	}
	if len(page.Samples) > f.PerPage {
		page.Samples, page.HasNext = page.Samples[:f.PerPage], true
	}
	return page, nil
}

// ExplainQuerySamples returns SQLite's query plan for a filter, for tests.
func (s *Store) ExplainQuerySamples(ctx context.Context, f QuerySampleFilter) ([]string, error) {
	f.normalize()
	query, args := s.querySampleQuery(f)
	return s.explain(ctx, query, args...)
}
