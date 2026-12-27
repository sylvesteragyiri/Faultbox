package store

import (
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What the Requests pages read. The charts and totals come from the whole
// app's rows: per minute for the last hour and day, per day for longer
// ranges. Routes only have a row per day.

// RequestWindow is a time range of requests: either the last Days days,
// today included, or the last Recent, in whole steps.
type RequestWindow struct {
	Days   int
	Recent time.Duration // at most 24 hours; 0 for a range of days
}

// Step is the width of one point of the window's trend.
func (w RequestWindow) Step() time.Duration {
	switch {
	case w.Recent == 0:
		return 24 * time.Hour
	case w.Recent <= time.Hour:
		return time.Minute
	}
	return 30 * time.Minute
}

func (w RequestWindow) steps() int {
	if w.Recent == 0 {
		return w.Days
	}
	return int(w.Recent / w.Step())
}

// From is the start of the window's first step.
func (w RequestWindow) From(now time.Time) time.Time {
	return now.UTC().Truncate(w.Step()).Add(-time.Duration(w.steps()-1) * w.Step())
}

// RoutesFrom is the first day whose routes belong to the window. Routes are
// totalled per day, so a shorter window takes in the whole of it.
func (w RequestWindow) RoutesFrom(now time.Time) time.Time {
	return w.From(now).Truncate(24 * time.Hour)
}

// RequestPoint is one step of a trend.
type RequestPoint struct {
	RequestCounts
	At time.Time
}

// requestCountsSelect sums every counter, in RequestCounts.dest order.
var requestCountsSelect = func() string {
	cols := []string{"SUM(ok)", "SUM(client_error)", "SUM(server_error)", "SUM(total_ms)", "MAX(max_ms)"}
	for i := range jobBuckets {
		cols = append(cols, "SUM(d"+strconv.Itoa(i)+")")
	}
	return strings.Join(cols, ", ")
}()

func (c *RequestCounts) dest() []any {
	d := []any{&c.OK, &c.ClientError, &c.ServerError, &c.TotalMs, &c.MaxMs}
	for i := range c.D {
		d = append(d, &c.D[i])
	}
	return d
}

// RequestRoute names one route. The zero value means all of them.
type RequestRoute struct {
	Method string
	Route  string
}

func (s *Store) requestOverviewQuery(sc TelemetryScope, w RequestWindow, r RequestRoute) (string, []any) {
	from := w.From(s.now()).UnixMilli()
	table, column, first, step := "app_request_daily_totals", "day", from/dayMs, "day"
	switch {
	case r.Route != "":
		table = "app_request_daily_counts"
	case w.Recent > 0:
		table, column, first = "app_request_minute_totals", "minute", from
		step = "minute - minute % " + strconv.FormatInt(w.Step().Milliseconds(), 10)
	}
	where, args := sc.where(column, first)
	if r.Route != "" {
		where += ` AND route = ? AND method = ?`
		args = append(args, r.Route, r.Method)
	}
	return `SELECT ` + step + `, ` + requestCountsSelect + ` FROM ` + table + where + ` GROUP BY 1`, args
}

// RequestOverview totals a window and its trend, oldest first, for the whole
// app or one route. A route's window must be a range of days.
func (s *Store) RequestOverview(ctx context.Context, sc TelemetryScope, w RequestWindow, r RequestRoute) (RequestCounts, []RequestPoint, error) {
	var sum RequestCounts
	from, step := w.From(s.now()), w.Step()
	query, args := s.requestOverviewQuery(sc, w, r)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return sum, nil, err
	}
	defer func() { _ = rows.Close() }()
	trend := make([]RequestPoint, w.steps())
	for i := range trend {
		trend[i].At = from.Add(time.Duration(i) * step)
	}
	for rows.Next() {
		var (
			at int64
			c  RequestCounts
		)
		if err := rows.Scan(append([]any{&at}, c.dest()...)...); err != nil {
			return sum, nil, err
		}
		if w.Recent == 0 {
			at *= dayMs
		}
		// An app whose clock is ahead can report a step that hasn't started.
		if i := min((at-from.UnixMilli())/step.Milliseconds(), int64(len(trend)-1)); i >= 0 {
			trend[i].add(c)
			sum.add(c)
		}
	}
	return sum, trend, rows.Err()
}

// ExplainRequestOverview returns SQLite's query plan, for tests.
func (s *Store) ExplainRequestOverview(ctx context.Context, sc TelemetryScope, w RequestWindow, r RequestRoute) ([]string, error) {
	query, args := s.requestOverviewQuery(sc, w, r)
	return s.explain(ctx, query, args...)
}

// RequestRouteStat is one route over a window.
type RequestRouteStat struct {
	RequestCounts
	RequestRoute
}

// The columns of the routes table that no other table has.
const (
	SortMethod      StatsSort = "method"
	SortRoute       StatsSort = "route"
	SortOK          StatsSort = "ok"
	SortClientError StatsSort = "client_error"
)

var requestRouteOrders = map[StatsSort]string{
	SortMethod:      `method`,
	SortRoute:       `LOWER(route)`,
	SortOK:          `SUM(ok)`,
	SortClientError: `SUM(client_error)`,
	SortFailing:     `SUM(server_error)`,
	SortBusiest:     `SUM(requests)`,
	SortSlowest:     `SUM(total_ms) / MAX(SUM(requests), 1)`,
	SortP95:         p95SQL("d", JobBucketBounds[:], `SUM(requests)`, `MAX(max_ms)`),
}

// RequestRoutes lists the routes of a window's days, by default the ones
// failing most first, and how many matched in all. Past the last route it
// returns none, and a total of 0.
func (s *Store) RequestRoutes(ctx context.Context, sc TelemetryScope, w RequestWindow, q StatsQuery) ([]RequestRouteStat, int, error) {
	query, args := s.requestRoutesQuery(sc, w, q)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var (
		out   []RequestRouteStat
		total int
	)
	for rows.Next() {
		var r RequestRouteStat
		if err := rows.Scan(append([]any{&total, &r.Method, &r.Route}, r.dest()...)...); err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

func (s *Store) requestRoutesQuery(sc TelemetryScope, w RequestWindow, q StatsQuery) (string, []any) {
	where, scope := sc.where("day", w.RoutesFrom(s.now()).UnixMilli()/dayMs)
	match, args := q.search(slices.Clone(scope), "method || ' ' || route")
	// Up to 2,000 routes a day per project add up to a lot of rows, so they are
	// ranked by the few columns that takes, and only the routes shown have all
	// their counters summed. The unary pluses keep SQLite reading the window by
	// day instead of every row in route order (see outgoingHostsQuery).
	args = append(append(args, q.Offset, q.Offset+q.Limit), scope...)
	return `WITH ranked AS (
	          SELECT COUNT(*) OVER () AS total, method AS m, route AS r, ROW_NUMBER() OVER (ORDER BY ` + q.order(requestRouteOrders, SortFailing) + `, SUM(requests) DESC, route, method) AS pos
	            FROM app_request_daily_counts` + where + match + ` GROUP BY +route, +method)
	        SELECT total, m, r, ` + requestCountsSelect + `
	          FROM (SELECT * FROM ranked WHERE pos > ? AND pos <= ?) CROSS JOIN app_request_daily_counts INDEXED BY idx_app_request_daily_counts_route` +
		where + ` AND route = r AND method = m GROUP BY pos ORDER BY pos`, args
}

// ExplainRequestRoutes returns SQLite's query plan, for tests.
func (s *Store) ExplainRequestRoutes(ctx context.Context, sc TelemetryScope, w RequestWindow, q StatsQuery) ([]string, error) {
	query, args := s.requestRoutesQuery(sc, w, q)
	return s.explain(ctx, query, args...)
}

// ---- examples ----

// RequestSampleFilter selects one route's examples.
type RequestSampleFilter struct {
	TelemetryScope
	RequestRoute
	Window  RequestWindow
	Kind    string // one of RequestKinds, or "" for any
	Page    int
	PerPage int
}

func (f *RequestSampleFilter) normalize() {
	if f.PerPage <= 0 || f.PerPage > 100 {
		f.PerPage = 25
	}
	f.Page = max(1, min(f.Page, MaxIssuePage))
}

// RequestSample is one stored example.
type RequestSample struct {
	NewRequestSample
	ID        int64
	ProjectID int64
	// IssueID is the issue the same request reported, or 0 without one.
	IssueID int64
}

// RequestSamplePage is one page of examples.
type RequestSamplePage struct {
	Samples []RequestSample
	Page    int
	PerPage int
	HasNext bool
}

// requestSampleColumns end with the issue, a lookup per listed request.
const requestSampleColumns = `s.id, s.project_id, s.environment, COALESCE(s.release, ''), s.method, s.route, s.status, s.kind, s.duration_ms,
	COALESCE(s.correlation_id, ''), s.occurred_at,
	(SELECT e.issue_id FROM events e
	  WHERE e.correlation_id = s.correlation_id AND +e.project_id = s.project_id
	  ORDER BY +e.occurred_at DESC LIMIT 1)`

func (s *Store) requestSampleQuery(f RequestSampleFilter) (string, []any) {
	// The unary pluses keep SQLite on the route's index, which is already in
	// time order, and the issue lookup on idx_events_correlation.
	where, args := ` WHERE s.route = ? AND s.method = ? AND s.occurred_at >= ?`, []any{f.Route, f.Method, f.Window.From(s.now()).UnixMilli()}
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
	return `SELECT ` + requestSampleColumns + ` FROM app_request_samples s` + where + ` ORDER BY s.occurred_at DESC, s.id DESC LIMIT ? OFFSET ?`,
		append(args, f.PerPage+1, (f.Page-1)*f.PerPage)
}

// RequestSamples returns one page of a route's examples, newest first.
func (s *Store) RequestSamples(ctx context.Context, f RequestSampleFilter) (RequestSamplePage, error) {
	f.normalize()
	query, args := s.requestSampleQuery(f)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return RequestSamplePage{}, err
	}
	defer func() { _ = rows.Close() }()
	page := RequestSamplePage{Page: f.Page, PerPage: f.PerPage}
	for rows.Next() {
		var (
			r     RequestSample
			at    int64
			issue sql.NullInt64
		)
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.Environment, &r.Release, &r.Method, &r.Route, &r.Status, &r.Kind, &r.DurationMs,
			&r.CorrelationID, &at, &issue); err != nil {
			return RequestSamplePage{}, err
		}
		r.At, r.IssueID = fromMs(at), issue.Int64
		page.Samples = append(page.Samples, r)
	}
	if err := rows.Err(); err != nil {
		return RequestSamplePage{}, err
	}
	if len(page.Samples) > f.PerPage {
		page.Samples, page.HasNext = page.Samples[:f.PerPage], true
	}
	return page, nil
}

// ExplainRequestSamples returns SQLite's query plan for a filter, for tests.
func (s *Store) ExplainRequestSamples(ctx context.Context, f RequestSampleFilter) ([]string, error) {
	f.normalize()
	query, args := s.requestSampleQuery(f)
	return s.explain(ctx, query, args...)
}
