package store

import (
	"context"
	"time"
)

// What the Octane page and the Octane alerts read.

// OctaneTotals sums a window. Busy and Workers are the most on one host at
// one moment.
type OctaneTotals struct {
	Reports   int64 // hourly rows; 0 when nothing was reported
	Busy      int64
	Workers   int64
	Saturated int64 // minutes
	Starts    int64
	Stops     int64
	Crashes   int64
	Stuck     int64
	Abandoned int64
	MaxMemory int64
}

func (t *OctaneTotals) add(o OctaneTotals) {
	t.Reports += o.Reports
	t.Busy, t.Workers, t.MaxMemory = max(t.Busy, o.Busy), max(t.Workers, o.Workers), max(t.MaxMemory, o.MaxMemory)
	t.Saturated += o.Saturated
	t.Starts += o.Starts
	t.Stops += o.Stops
	t.Crashes += o.Crashes
	t.Stuck += o.Stuck
	t.Abandoned += o.Abandoned
}

// OctaneStep is one step of a window's trend.
type OctaneStep struct {
	At time.Time
	OctaneTotals
}

// OctaneOverview totals a window, and each of its steps, oldest first.
func (s *Store) OctaneOverview(ctx context.Context, sc TelemetryScope, w OutgoingWindow) (OctaneTotals, []OctaneStep, error) {
	var t OctaneTotals
	step, from := w.Step(), w.from(s.now())
	trend := make([]OctaneStep, w.steps())
	for i := range trend {
		trend[i].At = from.Add(time.Duration(i) * step)
	}
	where, args := sc.where("hour", from.UnixMilli())
	//nolint:gosec // G202: where is built from constants
	query := `SELECT (hour - ?) / ? AS step, COUNT(*), MAX(max_busy), MAX(max_workers), SUM(saturated), SUM(starts), SUM(stops), SUM(crashes), SUM(stuck), SUM(abandoned), MAX(max_memory)
		   FROM octane_hourly_counts` + where + ` GROUP BY step`
	rows, err := s.reader.QueryContext(ctx, query, append([]any{from.UnixMilli(), step.Milliseconds()}, args...)...)
	if err != nil {
		return t, nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			i int
			p OctaneTotals
		)
		if err := rows.Scan(&i, &p.Reports, &p.Busy, &p.Workers, &p.Saturated, &p.Starts, &p.Stops, &p.Crashes, &p.Stuck, &p.Abandoned, &p.MaxMemory); err != nil {
			return t, nil, err
		}
		if i >= 0 && i < len(trend) {
			trend[i].OctaneTotals = p
		}
		t.add(p)
	}
	return t, trend, rows.Err()
}

// OctaneNow counts the workers of every host that is still reporting.
type OctaneNow struct {
	Busy       int64
	Total      int64
	Hosts      int64
	Saturated  int64     // hosts with every worker busy
	ReportedAt time.Time // the last report, however old; zero for none
}

// OctaneNow returns the present state.
func (s *Store) OctaneNow(ctx context.Context, sc TelemetryScope) (OctaneNow, error) {
	var (
		n    OctaneNow
		last int64
	)
	fresh := s.now().Add(-OctaneFresh).UnixMilli()
	where, args := sc.where("reported_at", 0)
	err := s.reader.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(busy) FILTER (WHERE reported_at >= ?1), 0), COALESCE(SUM(total) FILTER (WHERE reported_at >= ?1), 0),
		        COUNT(*) FILTER (WHERE reported_at >= ?1), COUNT(*) FILTER (WHERE reported_at >= ?1 AND busy >= total), COALESCE(MAX(reported_at), 0)
		   FROM octane_hosts`+where, append([]any{fresh}, args...)...).Scan(&n.Busy, &n.Total, &n.Hosts, &n.Saturated, &last) //nolint:gosec // G202: built from constants
	if last > 0 {
		n.ReportedAt = fromMs(last)
	}
	return n, err
}

// OctaneWorker is one running worker.
type OctaneWorker struct {
	ID          int64
	ProjectID   int64
	Environment string
	Host        string
	UUID        string
	State       string
	StartedAt   time.Time
	ActiveAt    time.Time
	Requests    int64
	Streams     int64
	Memory      int64
	Leak        int64 // bytes per 1,000 requests; 0 for none
	// The stuck request it's running, if any.
	Method     string
	Route      string
	Stream     bool
	DurationMs int64
	// Trend is its memory over the last hour, oldest first.
	Trend []int64
}

// The columns of the workers table that no other table has.
const (
	SortState   StatsSort = "state" // busy ones first
	SortMemory  StatsSort = "memory"
	SortStarted StatsSort = "started"
)

var octaneWorkerOrders = map[StatsSort]string{
	SortHost:    `w.host`,
	SortState:   `w.state = 'busy'`,
	SortBusiest: `w.requests`,
	SortMemory:  `w.memory`,
	SortStarted: `w.started_at`,
}

// OctaneRunningTotals counts the running workers.
type OctaneRunningTotals struct {
	Workers int
	Leaking int
}

// OctaneWorkers lists the running workers and counts them all. By default,
// busy ones come first, then the ones using most memory. q.Search is unused.
func (s *Store) OctaneWorkers(ctx context.Context, sc TelemetryScope, q StatsQuery) ([]OctaneWorker, OctaneRunningTotals, error) {
	var totals OctaneRunningTotals
	now := s.now()
	where, args := sc.whereOn("w.", "reported_at", now.Add(-OctaneFresh).UnixMilli())
	//nolint:gosec // G202: where is built from constants
	query := `SELECT w.id, w.project_id, w.environment, w.host, w.uuid, w.state, w.started_at, w.active_at, w.requests, w.streams, w.memory, w.leak,
		          COUNT(*) OVER (), COUNT(*) FILTER (WHERE w.leak > 0) OVER ()
		   FROM octane_workers w` + where + ` AND w.state IN ('idle', 'busy')
		  ORDER BY ` + q.order(octaneWorkerOrders, SortState) + `, w.state = 'busy' DESC, w.memory DESC, w.id LIMIT ?`
	rows, err := s.reader.QueryContext(ctx, query, append(args, q.Limit)...)
	if err != nil {
		return nil, totals, err
	}
	defer func() { _ = rows.Close() }()
	var out []OctaneWorker
	index := map[int64]int{}
	for rows.Next() {
		var (
			w               OctaneWorker
			started, active int64
		)
		if err := rows.Scan(&w.ID, &w.ProjectID, &w.Environment, &w.Host, &w.UUID, &w.State, &started, &active, &w.Requests, &w.Streams, &w.Memory, &w.Leak, &totals.Workers, &totals.Leaking); err != nil {
			return nil, totals, err
		}
		w.StartedAt, w.ActiveAt = fromMs(started), fromMs(active)
		index[w.ID] = len(out)
		out = append(out, w)
	}
	if err := rows.Err(); err != nil || len(out) == 0 {
		return nil, totals, err
	}
	if err := s.octaneTrends(ctx, out, index, now.Add(-time.Hour)); err != nil {
		return nil, totals, err
	}
	return out, totals, s.octaneCurrent(ctx, sc, out, now)
}

// octaneTrends adds the memory samples of every listed worker in one query.
func (s *Store) octaneTrends(ctx context.Context, workers []OctaneWorker, index map[int64]int, from time.Time) error {
	args := make([]any, 0, len(workers)+1)
	marks := make([]byte, 0, 2*len(workers))
	for _, w := range workers {
		args = append(args, w.ID)
		marks = append(marks, '?', ',')
	}
	rows, err := s.reader.QueryContext(ctx,
		`SELECT worker_id, memory FROM octane_samples WHERE worker_id IN (`+string(marks[:len(marks)-1])+`) AND sampled_at >= ? ORDER BY worker_id, sampled_at`, //nolint:gosec // G202: placeholders only
		append(args, from.UnixMilli())...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, memory int64
		if err := rows.Scan(&id, &memory); err != nil {
			return err
		}
		w := &workers[index[id]]
		w.Trend = append(w.Trend, memory)
	}
	return rows.Err()
}

// octaneCurrent adds the stuck request each busy worker is running.
func (s *Store) octaneCurrent(ctx context.Context, sc TelemetryScope, workers []OctaneWorker, now time.Time) error {
	type key struct {
		project int64
		uuid    string
	}
	busy := map[key]*OctaneWorker{}
	for i := range workers {
		if workers[i].State == OctaneBusy {
			busy[key{workers[i].ProjectID, workers[i].UUID}] = &workers[i]
		}
	}
	if len(busy) == 0 {
		return nil
	}
	where, args := sc.where("reported_at", now.Add(-OctaneFresh).UnixMilli())
	rows, err := s.reader.QueryContext(ctx,
		`SELECT project_id, worker_uuid, method, route, stream, duration_ms FROM octane_requests`+where+` AND ended = 'running'`, args...) //nolint:gosec // G202: built from constants
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			k key
			w OctaneWorker
		)
		if err := rows.Scan(&k.project, &k.uuid, &w.Method, &w.Route, &w.Stream, &w.DurationMs); err != nil {
			return err
		}
		if b := busy[k]; b != nil {
			b.Method, b.Route, b.Stream, b.DurationMs = w.Method, w.Route, w.Stream, w.DurationMs
		}
	}
	return rows.Err()
}

// Which requests OctaneRequests lists.
const (
	OctaneKindRequests = "requests" // stuck, not streamed
	OctaneKindStreams  = "streams"  // stuck streams
	OctaneKindCrashed  = "crashed"  // a worker crashed in it
)

// OctaneRequest is a stored request.
type OctaneRequest struct {
	ProjectID   int64
	Environment string
	Host        string
	Method      string
	Route       string
	UserID      string
	Stream      bool
	End         string
	StartedAt   time.Time
	DurationMs  int64
	Lost        bool // reported as running, then never again
}

// OctaneRequests lists the newest requests of a window.
func (s *Store) OctaneRequests(ctx context.Context, sc TelemetryScope, w OutgoingWindow, kind string, limit int) ([]OctaneRequest, error) {
	now := s.now()
	where, args := sc.where("started_at", w.from(now).UnixMilli())
	switch kind {
	case OctaneKindRequests:
		where += ` AND stream = 0 AND stuck = 1`
	case OctaneKindStreams:
		where += ` AND stream = 1 AND stuck = 1`
	case OctaneKindCrashed:
		where += ` AND ended = 'crashed'`
	}
	//nolint:gosec // G202: where is built from constants
	query := `SELECT project_id, environment, host, method, route, COALESCE(user_id, ''), stream, ended, started_at, duration_ms, ended = 'running' AND reported_at < ?
		   FROM octane_requests` + where + ` ORDER BY started_at DESC LIMIT ?`
	rows, err := s.reader.QueryContext(ctx, query,
		append(append([]any{now.Add(-OctaneFresh).UnixMilli()}, args...), limit)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OctaneRequest
	for rows.Next() {
		var (
			r       OctaneRequest
			started int64
		)
		if err := rows.Scan(&r.ProjectID, &r.Environment, &r.Host, &r.Method, &r.Route, &r.UserID, &r.Stream, &r.End, &started, &r.DurationMs, &r.Lost); err != nil {
			return nil, err
		}
		r.StartedAt = fromMs(started)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---- alerts ----

// OctaneRule is what an Octane alert is about.
type OctaneRule string

// The rules.
const (
	OctaneRuleStuck     OctaneRule = "stuck"     // subject: the route
	OctaneRuleSaturated OctaneRule = "saturated" // subject: the host
	OctaneRuleLeak      OctaneRule = "leak"      // subject: the host
	OctaneRuleCrashes   OctaneRule = "crashes"   // no subject
)

// OctaneCondition is something wrong now.
type OctaneCondition struct {
	ProjectID   int64
	Environment string
	Rule        OctaneRule
	Subject     string
	Count       int64 // requests, busy workers, leaking workers or crashes
	Value       int64 // longest run in ms, all workers, or bytes per 1,000 requests
	Stream      bool  // every stuck request is a stream
}

// OctaneConditions returns everything an alert may be about.
func (s *Store) OctaneConditions(ctx context.Context) ([]OctaneCondition, error) {
	now := s.now()
	fresh := now.Add(-OctaneFresh).UnixMilli()
	// All workers were busy in one report: that happens. In two in a row,
	// requests are waiting.
	rows, err := s.reader.QueryContext(ctx,
		`SELECT project_id, environment, 'stuck', route, COUNT(*), MAX(duration_ms), MIN(stream)
		   FROM octane_requests WHERE reported_at >= ?1 AND stuck = 1 GROUP BY project_id, environment, route
		 UNION ALL
		 SELECT project_id, environment, 'saturated', host, busy, total, 0
		   FROM octane_hosts WHERE reported_at >= ?1 AND reported_at > saturated_since
		 UNION ALL
		 SELECT project_id, environment, 'leak', host, COUNT(*), MAX(leak), 0
		   FROM octane_workers WHERE reported_at >= ?1 AND leak > 0 AND state IN ('idle', 'busy') GROUP BY project_id, environment, host
		 UNION ALL
		 SELECT project_id, environment, 'crashes', '', COUNT(*), 0, 0
		   FROM octane_workers WHERE state = 'crashed' AND active_at >= ?2 GROUP BY project_id, environment`,
		fresh, now.Add(-time.Hour).UnixMilli())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OctaneCondition
	for rows.Next() {
		var c OctaneCondition
		if err := rows.Scan(&c.ProjectID, &c.Environment, &c.Rule, &c.Subject, &c.Count, &c.Value, &c.Stream); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// OctaneAlertKey identifies what a channel was alerted about.
type OctaneAlertKey struct {
	ChannelID   int64
	ProjectID   int64
	Environment string
	Rule        OctaneRule
	Subject     string
}

// OctaneAlert is the state of one alert.
type OctaneAlert struct {
	OctaneAlertKey
	Active    bool // it isn't over yet
	AlertedAt time.Time
}

// OctaneAlerts returns every stored alert state.
func (s *Store) OctaneAlerts(ctx context.Context) ([]OctaneAlert, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT channel_id, project_id, environment, rule, subject, active, alerted_at FROM octane_alerts`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OctaneAlert
	for rows.Next() {
		var (
			a  OctaneAlert
			at int64
		)
		if err := rows.Scan(&a.ChannelID, &a.ProjectID, &a.Environment, &a.Rule, &a.Subject, &a.Active, &at); err != nil {
			return nil, err
		}
		a.AlertedAt = fromMs(at)
		out = append(out, a)
	}
	return out, rows.Err()
}

// SaveOctaneAlert stores an alert's state.
func (s *Store) SaveOctaneAlert(ctx context.Context, a OctaneAlert) error {
	_, err := s.writer.ExecContext(ctx,
		`INSERT INTO octane_alerts (channel_id, project_id, environment, rule, subject, active, alerted_at) VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (channel_id, project_id, environment, rule, subject) DO UPDATE SET active = excluded.active, alerted_at = excluded.alerted_at`,
		a.ChannelID, a.ProjectID, a.Environment, a.Rule, a.Subject, a.Active, a.AlertedAt.UnixMilli())
	return err
}

// DeleteOctaneAlert forgets an alert.
func (s *Store) DeleteOctaneAlert(ctx context.Context, k OctaneAlertKey) error {
	_, err := s.writer.ExecContext(ctx,
		`DELETE FROM octane_alerts WHERE channel_id = ? AND project_id = ? AND environment = ? AND rule = ? AND subject = ?`,
		k.ChannelID, k.ProjectID, k.Environment, k.Rule, k.Subject)
	return err
}
