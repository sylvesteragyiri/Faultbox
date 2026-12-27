package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What the Outgoing page reads. Each range reads the totals of its chart's
// step: the last hour 5-minute totals, the last day hourly ones and longer
// ranges daily ones. So no range reads more than 30 rows per host,
// environment and project, and never a row per call.

// OutgoingWindow is a time range of outgoing calls: either the last Days
// days, today included, or the last Recent. A recent range covers whole
// steps of the chart, so the totals always add up to the bars.
type OutgoingWindow struct {
	Days   int
	Recent time.Duration // at most 24 hours; 0 for a range of days
}

// Step is the width of one point of the window's trend.
func (w OutgoingWindow) Step() time.Duration {
	switch {
	case w.Recent == 0:
		return 24 * time.Hour
	case w.Recent <= 2*time.Hour:
		return OutgoingPeriod
	}
	return time.Hour
}

// steps is the number of points in the window's trend.
func (w OutgoingWindow) steps() int {
	if w.Recent == 0 {
		return w.Days
	}
	return int(w.Recent / w.Step())
}

// from is the start of the window's first step.
func (w OutgoingWindow) from(now time.Time) time.Time {
	return now.UTC().Truncate(w.Step()).Add(-time.Duration(w.steps()-1) * w.Step())
}

// source returns the table that answers the window, its time column, and
// that column's first value. The table's rows are one step of the window.
func (w OutgoingWindow) source(now time.Time) (table, column string, first int64) {
	from := w.from(now).UnixMilli()
	switch w.Step() {
	case 24 * time.Hour:
		return "app_outgoing_daily_counts", "day", from / dayMs
	case time.Hour:
		return "app_outgoing_hourly_counts", "hour", from
	}
	return "app_outgoing_counts", "period", from
}

// OutgoingTotals are counters summed over a window.
type OutgoingTotals struct {
	Calls            int64
	OK               int64
	ClientError      int64
	RateLimited      int64
	ServerError      int64
	TimedOut         int64
	ConnectionFailed int64
	TotalMs          int64
	MaxMs            int64
	D                [jobBuckets]int64
}

// Failures counts the calls where the host failed: a 5xx, a timeout or no
// connection. A 4xx is an answer, so it isn't one.
func (t OutgoingTotals) Failures() int64 { return t.ServerError + t.TimedOut + t.ConnectionFailed }

// FailurePercent is Failures as a percentage of all calls, to one decimal.
func (t OutgoingTotals) FailurePercent() float64 { return percent1(t.Failures(), t.Calls) }

// AvgMs is the mean duration.
func (t OutgoingTotals) AvgMs() int64 {
	if t.Calls == 0 {
		return 0
	}
	return t.TotalMs / t.Calls
}

// P50Ms is the approximate median duration (see JobBucketBounds).
func (t OutgoingTotals) P50Ms() int64 { return bucketPercentile(t.D, t.Calls, 50, t.MaxMs) }

// P95Ms is the approximate 95th percentile duration.
func (t OutgoingTotals) P95Ms() int64 { return bucketPercentile(t.D, t.Calls, 95, t.MaxMs) }

// add merges o into t.
func (t *OutgoingTotals) add(o OutgoingTotals) {
	t.Calls += o.Calls
	t.OK += o.OK
	t.ClientError += o.ClientError
	t.RateLimited += o.RateLimited
	t.ServerError += o.ServerError
	t.TimedOut += o.TimedOut
	t.ConnectionFailed += o.ConnectionFailed
	t.TotalMs += o.TotalMs
	t.MaxMs = max(t.MaxMs, o.MaxMs)
	for i, n := range o.D {
		t.D[i] += n
	}
}

// outgoingTotalsSelect sums every counter, in OutgoingTotals.dest order.
var outgoingTotalsSelect = func() string {
	var cols []string
	for _, c := range []string{"calls", "ok", "client_error", "rate_limited", "server_error", "timed_out", "connection_failed", "total_ms"} {
		cols = append(cols, "COALESCE(SUM("+c+"), 0)")
	}
	cols = append(cols, "COALESCE(MAX(max_ms), 0)")
	for i := range jobBuckets {
		cols = append(cols, "COALESCE(SUM(d"+strconv.Itoa(i)+"), 0)")
	}
	return strings.Join(cols, ", ")
}()

func (t *OutgoingTotals) dest() []any {
	d := []any{&t.Calls, &t.OK, &t.ClientError, &t.RateLimited, &t.ServerError, &t.TimedOut, &t.ConnectionFailed, &t.TotalMs, &t.MaxMs}
	for i := range t.D {
		d = append(d, &t.D[i])
	}
	return d
}

// outgoingWhere scopes a query on a totals table, to one host if host is set.
func (s *Store) outgoingWhere(sc TelemetryScope, w OutgoingWindow, host string) (table, column, where string, args []any) {
	table, column, first := w.source(s.now())
	where, args = sc.where(column, first)
	if host != "" {
		where += ` AND host = ?`
		args = append(args, host)
	}
	return table, column, where, args
}

// OutgoingPoint is one step of a window's trend.
type OutgoingPoint struct {
	At time.Time
	OutgoingTotals
}

// OutgoingOverview totals a window, for one host or, when host is empty, all
// of them, and per step, oldest first. One query answers both, because a
// window can hold a row per host, environment and project for every step.
func (s *Store) OutgoingOverview(ctx context.Context, sc TelemetryScope, w OutgoingWindow, host string) (OutgoingTotals, []OutgoingPoint, error) {
	var sum OutgoingTotals
	from, step := w.from(s.now()), w.Step()
	query, args := s.outgoingOverviewQuery(sc, w, host)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return sum, nil, err
	}
	defer func() { _ = rows.Close() }()
	trend := make([]OutgoingPoint, w.steps())
	for i := range trend {
		trend[i].At = from.Add(time.Duration(i) * step)
	}
	for rows.Next() {
		var (
			at int64
			t  OutgoingTotals
		)
		if err := rows.Scan(append([]any{&at}, t.dest()...)...); err != nil {
			return sum, nil, err
		}
		if w.Recent == 0 {
			at *= dayMs
		}
		i := (at - from.UnixMilli()) / step.Milliseconds()
		// An app whose clock is ahead can report a step that hasn't started.
		if i = min(i, int64(len(trend)-1)); i >= 0 {
			trend[i].add(t)
			sum.add(t)
		}
	}
	return sum, trend, rows.Err()
}

func (s *Store) outgoingOverviewQuery(sc TelemetryScope, w OutgoingWindow, host string) (string, []any) {
	table, column, where, args := s.outgoingWhere(sc, w, host)
	// Grouped by the stored time, which the index is sorted by. Grouping by
	// step instead would make SQLite sort every row first.
	return `SELECT ` + column + `, ` + outgoingTotalsSelect + ` FROM ` + table + where + ` GROUP BY ` + column, args //nolint:gosec // G202: built from constants
}

// ExplainOutgoingOverview returns SQLite's query plan for OutgoingOverview,
// for tests.
func (s *Store) ExplainOutgoingOverview(ctx context.Context, sc TelemetryScope, w OutgoingWindow, host string) ([]string, error) {
	query, args := s.outgoingOverviewQuery(sc, w, host)
	return s.explain(ctx, query, args...)
}

// OutgoingHostStat is one host over a window.
type OutgoingHostStat struct {
	OutgoingTotals
	Host string
}

// OutgoingHosts lists the hosts called in a window, by default the ones
// failing most first, and counts all that match.
func (s *Store) OutgoingHosts(ctx context.Context, sc TelemetryScope, w OutgoingWindow, q StatsQuery) ([]OutgoingHostStat, int, error) {
	query, args := s.outgoingHostsQuery(sc, w, q)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []OutgoingHostStat
	for rows.Next() {
		var h OutgoingHostStat
		if err := rows.Scan(append([]any{&h.Host}, h.dest()...)...); err != nil {
			return nil, 0, err
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	slices.SortFunc(out, func(a, b OutgoingHostStat) int { return compareOutgoingHosts(a, b, q) })
	return out[min(len(out), q.Offset):min(len(out), q.Offset+q.Limit)], len(out), nil
}

func (s *Store) outgoingHostsQuery(sc TelemetryScope, w OutgoingWindow, q StatsQuery) (string, []any) {
	table, column, first := w.source(s.now())
	where, args := sc.where(column, first)
	match, args := q.search(args, "host")
	// The unary plus keeps SQLite reading the window by time. Left alone it
	// reads every row in host order from the host index, to skip a sort,
	// and looks each one up: about three times slower.
	return `SELECT host, ` + outgoingTotalsSelect + ` FROM ` + table + where + match + ` GROUP BY +host`, args //nolint:gosec // G202: built from constants
}

// ExplainOutgoingHosts returns SQLite's query plan for OutgoingHosts, for
// tests.
func (s *Store) ExplainOutgoingHosts(ctx context.Context, sc TelemetryScope, w OutgoingWindow, q StatsQuery) ([]string, error) {
	query, args := s.outgoingHostsQuery(sc, w, q)
	return s.explain(ctx, query, args...)
}

// The columns of the hosts table that no other table has.
const (
	SortHost        StatsSort = "host"
	SortRateLimited StatsSort = "rate_limited"
	SortTimeouts    StatsSort = "timeouts"
)

// compareOutgoingHosts orders two hosts by a column. Ties go to the busier
// one, then by name, so the order is stable.
func compareOutgoingHosts(a, b OutgoingHostStat, q StatsQuery) int {
	var by int
	switch q.Sort {
	case SortHost:
		by = cmp.Compare(a.Host, b.Host)
	case SortBusiest:
		by = cmp.Compare(a.Calls, b.Calls)
	case SortClientError:
		by = cmp.Compare(a.ClientError, b.ClientError)
	case SortRateLimited:
		by = cmp.Compare(a.RateLimited, b.RateLimited)
	case SortTimeouts:
		by = cmp.Compare(a.TimedOut, b.TimedOut)
	case SortRate:
		// Compared as fractions: FailurePercent is rounded.
		by = cmp.Compare(a.Failures()*b.Calls, b.Failures()*a.Calls)
	case SortP95:
		by = cmp.Or(cmp.Compare(a.P95Ms(), b.P95Ms()), cmp.Compare(a.AvgMs(), b.AvgMs()))
	case SortMax:
		by = cmp.Compare(a.MaxMs, b.MaxMs)
	default:
		by = cmp.Compare(a.Failures(), b.Failures())
	}
	if !q.Asc {
		by = -by
	}
	return cmp.Or(by, cmp.Compare(b.Calls, a.Calls), cmp.Compare(a.Host, b.Host))
}

// ---- samples ----

// The two kinds of sample.
const (
	OutgoingKindFailed = "failed"
	OutgoingKindSlow   = "slow"
)

// OutgoingSampleFilter selects one host's sampled calls. Zero values mean
// "any".
type OutgoingSampleFilter struct {
	TelemetryScope
	Window  OutgoingWindow
	Host    string
	Kind    string // OutgoingKindFailed or OutgoingKindSlow
	Outcome string
	Page    int
	PerPage int
}

func (f *OutgoingSampleFilter) normalize() {
	if f.PerPage <= 0 || f.PerPage > 100 {
		f.PerPage = 25
	}
	f.Page = max(1, min(f.Page, MaxIssuePage))
}

// OutgoingSample is one stored slow or failed call.
type OutgoingSample struct {
	NewOutgoingSample
	ID        int64
	ProjectID int64
	// IssueID is the issue reported by the same request, job or command, or
	// 0 when Faultbox has none.
	IssueID int64
	PartOf
}

// OutgoingSamplePage is one page of sampled calls.
type OutgoingSamplePage struct {
	Samples []OutgoingSample
	Page    int
	PerPage int
	HasNext bool
}

// The issue is a lookup per listed call (at most a page). The unary pluses
// keep SQLite on idx_events_correlation, which finds a handful of events;
// left alone it reads the project's whole history in time order.
const outgoingSampleColumns = `s.id, s.project_id, s.environment, COALESCE(s.release, ''), s.method, s.host, s.path, s.status, s.outcome,
	s.duration_ms, COALESCE(s.correlation_id, ''), s.occurred_at,
	(SELECT e.issue_id FROM events e
	  WHERE e.correlation_id = s.correlation_id AND +e.project_id = s.project_id
	  ORDER BY +e.occurred_at DESC LIMIT 1),
	COALESCE(s.origin, ''),` + partOfColumns

func (s *Store) outgoingSampleQuery(f OutgoingSampleFilter) (string, []any) {
	where, args := f.whereOn("s.", "occurred_at", f.Window.from(s.now()).UnixMilli())
	add := func(clause string, a any) { where += " AND " + clause; args = append(args, a) }
	add("s.host = ?", f.Host)
	if f.Kind != "" {
		column := "s.failed"
		if f.ProjectID == 0 {
			column = "+s.failed" // search by host, not through every host's failures
		}
		add(column+" = ?", f.Kind == OutgoingKindFailed)
	}
	if f.Outcome != "" {
		add("s.outcome = ?", f.Outcome)
	}
	return `SELECT ` + outgoingSampleColumns + ` FROM app_outgoing_samples s` + where +
		` ORDER BY s.occurred_at DESC, s.id DESC LIMIT ? OFFSET ?`, append(args, f.PerPage+1, (f.Page-1)*f.PerPage)
}

// OutgoingSamples returns one page of a host's slow and failed calls,
// newest first.
func (s *Store) OutgoingSamples(ctx context.Context, f OutgoingSampleFilter) (OutgoingSamplePage, error) {
	f.normalize()
	query, args := s.outgoingSampleQuery(f)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return OutgoingSamplePage{}, err
	}
	defer func() { _ = rows.Close() }()
	page := OutgoingSamplePage{Page: f.Page, PerPage: f.PerPage}
	for rows.Next() {
		var (
			c             OutgoingSample
			status, issue sql.NullInt64
			at            int64
		)
		if err := rows.Scan(&c.ID, &c.ProjectID, &c.Environment, &c.Release, &c.Method, &c.Host, &c.Path, &status, &c.Outcome,
			&c.DurationMs, &c.CorrelationID, &at, &issue, &c.Origin, &c.RequestID, &c.JobRunID); err != nil {
			return OutgoingSamplePage{}, err
		}
		if status.Valid {
			n := int(status.Int64)
			c.Status = &n
		}
		c.At, c.IssueID = fromMs(at), issue.Int64
		page.Samples = append(page.Samples, c)
	}
	if err := rows.Err(); err != nil {
		return OutgoingSamplePage{}, err
	}
	if len(page.Samples) > f.PerPage {
		page.Samples, page.HasNext = page.Samples[:f.PerPage], true
	}
	return page, nil
}

// ExplainOutgoingSamples returns SQLite's query plan for a filter, for tests.
func (s *Store) ExplainOutgoingSamples(ctx context.Context, f OutgoingSampleFilter) ([]string, error) {
	f.normalize()
	query, args := s.outgoingSampleQuery(f)
	return s.explain(ctx, query, args...)
}
