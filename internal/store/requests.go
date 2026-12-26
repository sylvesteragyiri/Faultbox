package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Requests: the HTTP requests the monitored apps answer (M10). The SDK
// totals them per route and hour, and per minute for the whole app, so the
// cost here follows the number of routes, never the traffic. Routes are kept
// per day; the whole app per minute (short-lived, see retention.go) and per
// day. Only a capped number of examples are stored one by one.

// Why a request was kept as an example.
const (
	RequestFailed  = "failed" // 5xx
	RequestSlow    = "slow"
	RequestSampled = "sampled" // picked at random
)

// RequestKinds lists every kind, for validation and filters.
var RequestKinds = []string{RequestFailed, RequestSlow, RequestSampled}

// What bounds the stored rows, whatever the apps send.
const (
	// RequestRouteCap bounds the distinct routes kept per project and day.
	// Past it, new ones are counted under RequestOther.
	RequestRouteCap = 2000
	// RequestOther is the route of requests past RequestRouteCap.
	RequestOther = "(other)"
	// RequestNotFound is the route of requests that matched none, so bots
	// probing random paths share one row.
	RequestNotFound = "(not found)"

	// RequestRouteSampleCap and RequestProjectSampleCap bound the examples
	// kept a day. Both are shared out between the kinds (requestSampleCaps),
	// so that random ones never crowd out the failures.
	RequestRouteSampleCap   = 20
	RequestProjectSampleCap = 2000
)

// requestSampleCaps gives half of both caps to failed requests and a quarter
// to each other kind.
func requestSampleCaps(kind string) (route, project int) {
	if kind == RequestFailed {
		return RequestRouteSampleCap / 2, RequestProjectSampleCap / 2
	}
	return RequestRouteSampleCap / 4, RequestProjectSampleCap / 4
}

// RequestCounts are the counters of every requests table.
type RequestCounts struct {
	OK          int64 // 1xx to 3xx
	ClientError int64 // 4xx
	ServerError int64 // 5xx
	TotalMs     int64
	MaxMs       int64
	D           [jobBuckets]int64 // per duration bucket, see JobBucketBounds
}

// Requests is every counted request.
func (c RequestCounts) Requests() int64 { return c.OK + c.ClientError + c.ServerError }

// ErrorPercent is the share of 5xx answers, to one decimal. A 4xx is often
// a normal answer, so it doesn't count.
func (c RequestCounts) ErrorPercent() float64 { return percent1(c.ServerError, c.Requests()) }

// AvgMs is the mean duration.
func (c RequestCounts) AvgMs() int64 {
	if n := c.Requests(); n > 0 {
		return c.TotalMs / n
	}
	return 0
}

// P50Ms is the approximate median duration (see JobBucketBounds).
func (c RequestCounts) P50Ms() int64 { return bucketPercentile(c.D, c.Requests(), 50, c.MaxMs) }

// P95Ms is the approximate 95th percentile duration.
func (c RequestCounts) P95Ms() int64 { return bucketPercentile(c.D, c.Requests(), 95, c.MaxMs) }

// add merges o into c.
func (c *RequestCounts) add(o RequestCounts) {
	c.OK += o.OK
	c.ClientError += o.ClientError
	c.ServerError += o.ServerError
	c.TotalMs += o.TotalMs
	c.MaxMs = max(c.MaxMs, o.MaxMs)
	for i, n := range o.D {
		c.D[i] += n
	}
}

// NewRequestCount totals one route's requests in one hour.
type NewRequestCount struct {
	RequestCounts
	Environment string
	Method      string // empty for RequestNotFound and RequestOther
	Route       string
	At          time.Time
}

// NewRequestMinute totals an app's requests in one minute.
type NewRequestMinute struct {
	RequestCounts
	Environment string
	At          time.Time
}

// NewRequestSample is one request kept as an example.
type NewRequestSample struct {
	Environment   string
	Release       string
	Method        string
	Route         string
	Status        int
	Kind          string
	DurationMs    int64
	CorrelationID string
	At            time.Time
	Breakdown     *TimeBreakdown // nil when it wasn't sent; only read by RequestExample
}

// requestUpsert adds one total to a table with the given primary key.
func requestUpsert(table string, key ...string) string {
	cols := []string{"requests", "ok", "client_error", "server_error", "total_ms"}
	for i := range jobBuckets {
		cols = append(cols, "d"+strconv.Itoa(i))
	}
	var sets strings.Builder
	for _, c := range cols {
		sets.WriteString(c + " = " + c + " + excluded." + c + ", ")
	}
	k := strings.Join(key, ", ")
	return `INSERT INTO ` + table + ` (` + k + `, ` + strings.Join(cols, ", ") + `, max_ms)
	        VALUES (?` + strings.Repeat(", ?", len(key)+len(cols)) + `)
	        ON CONFLICT (` + k + `) DO UPDATE SET ` + sets.String() + `max_ms = MAX(max_ms, excluded.max_ms)`
}

var (
	requestRouteUpsert  = requestUpsert("app_request_daily_counts", "day", "project_id", "environment", "route", "method")
	requestMinuteUpsert = requestUpsert("app_request_minute_totals", "minute", "project_id", "environment")
	requestDayUpsert    = requestUpsert("app_request_daily_totals", "day", "project_id", "environment")
)

// requestKey is one row of a totals table. at is a minute or a day.
type requestKey struct {
	at                 int64
	env, route, method string // no route in the whole app's tables
}

// requestTotals adds up a batch's totals per row, in a stable order, so each
// row is written once.
type requestTotals struct {
	rows  map[requestKey]*RequestCounts
	order []requestKey
}

func (t *requestTotals) add(k requestKey, c RequestCounts) {
	if row := t.rows[k]; row != nil {
		row.add(c)
		return
	}
	if t.rows == nil {
		t.rows = map[requestKey]*RequestCounts{}
	}
	t.rows[k] = &c
	t.order = append(t.order, k)
}

func (t *requestTotals) store(ctx context.Context, tx *sql.Tx, projectID int64, query string, routes bool) error {
	if len(t.order) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, k := range t.order {
		c := t.rows[k]
		args := []any{k.at, projectID, k.env}
		if routes {
			args = append(args, k.route, k.method)
		}
		args = append(args, c.Requests(), c.OK, c.ClientError, c.ServerError, c.TotalMs)
		for _, n := range c.D {
			args = append(args, n)
		}
		if _, err := stmt.ExecContext(ctx, append(args, c.MaxMs)...); err != nil {
			return err
		}
	}
	return nil
}

// requestRoutes applies RequestRouteCap to a batch's routes.
type requestRoutes struct{ names *nameCap }

func newRequestRoutes(tx *sql.Tx, projectID int64) requestRoutes {
	return requestRoutes{newNameCap(tx, projectID,
		`SELECT DISTINCT method || ' ' || route FROM app_request_daily_counts WHERE day = ? AND project_id = ? AND method != ''`,
		RequestRouteCap, RequestOther)}
}

func (r requestRoutes) resolve(ctx context.Context, day int64, method, route string) (string, string, error) {
	if method == "" { // (not found) and (other) don't use up the cap
		return method, route, nil
	}
	name, err := r.names.resolve(ctx, day, method+" "+route)
	if err != nil || name == RequestOther {
		return "", RequestOther, err
	}
	return method, route, nil
}

// ingestRequests adds a batch's totals to the tables per route, minute and
// day, and keeps its examples, up to the daily caps.
func ingestRequests(ctx context.Context, tx *sql.Tx, projectID int64, b TelemetryBatch) error {
	routes := newRequestRoutes(tx, projectID)
	var perRoute, perDay, perMinute requestTotals
	for _, c := range b.Requests {
		day := c.At.UnixMilli() / dayMs
		method, route, err := routes.resolve(ctx, day, c.Method, c.Route)
		if err != nil {
			return fmt.Errorf("request routes: %w", err)
		}
		perRoute.add(requestKey{day, c.Environment, route, method}, c.RequestCounts)
		perDay.add(requestKey{at: day, env: c.Environment}, c.RequestCounts)
	}
	for _, c := range b.RequestMinutes {
		at := c.At.UnixMilli()
		perMinute.add(requestKey{at: at - at%time.Minute.Milliseconds(), env: c.Environment}, c.RequestCounts)
	}
	if err := perRoute.store(ctx, tx, projectID, requestRouteUpsert, true); err != nil {
		return fmt.Errorf("request totals per route: %w", err)
	}
	if err := perDay.store(ctx, tx, projectID, requestDayUpsert, false); err != nil {
		return fmt.Errorf("request totals per day: %w", err)
	}
	if err := perMinute.store(ctx, tx, projectID, requestMinuteUpsert, false); err != nil {
		return fmt.Errorf("request totals per minute: %w", err)
	}
	return ingestRequestSamples(ctx, tx, projectID, routes, b.RequestSamples)
}

func ingestRequestSamples(ctx context.Context, tx *sql.Tx, projectID int64, routes requestRoutes, samples []NewRequestSample) error {
	type capKey struct {
		day                 int64
		route, method, kind string // no route for the whole project
	}
	kept := map[capKey]int{}
	count := func(k capKey, query string, args ...any) (int, error) {
		n, ok := kept[k]
		if !ok {
			if err := tx.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
				return 0, fmt.Errorf("count example requests: %w", err)
			}
			kept[k] = n
		}
		return n, nil
	}
	for _, s := range samples {
		at := s.At.UnixMilli()
		day := at / dayMs
		method, route, err := routes.resolve(ctx, day, s.Method, s.Route)
		if err != nil {
			return fmt.Errorf("request routes: %w", err)
		}
		routeCap, projectCap := requestSampleCaps(s.Kind)
		ofProject := capKey{day: day, kind: s.Kind}
		n, err := count(ofProject, `SELECT COUNT(*) FROM app_request_samples
			WHERE project_id = ? AND kind = ? AND occurred_at >= ? AND occurred_at < ?`, projectID, s.Kind, day*dayMs, (day+1)*dayMs)
		if err != nil {
			return err
		}
		if n >= projectCap {
			continue
		}
		ofRoute := capKey{day, route, method, s.Kind}
		n, err = count(ofRoute, `SELECT COUNT(*) FROM app_request_samples
			WHERE route = ? AND method = ? AND occurred_at >= ? AND occurred_at < ? AND +project_id = ? AND +kind = ?`,
			route, method, day*dayMs, (day+1)*dayMs, projectID, s.Kind)
		if err != nil {
			return err
		}
		if n >= routeCap {
			continue
		}
		breakdown, err := encodeBreakdown(s.Breakdown)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO app_request_samples (project_id, environment, release, method, route, status, kind, duration_ms, correlation_id, occurred_at, breakdown)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			projectID, s.Environment, nullString(s.Release), method, route, s.Status, s.Kind, s.DurationMs, nullString(s.CorrelationID), at, breakdown); err != nil {
			return fmt.Errorf("insert example request: %w", err)
		}
		kept[ofProject]++
		kept[ofRoute]++
	}
	return nil
}
