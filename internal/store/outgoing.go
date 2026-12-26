package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Outgoing requests: the calls the monitored apps make to other services.
// The SDK totals them per host and 5-minute period, so the cost here follows
// the number of hosts, never the number of calls. They are stored per 5
// minutes, per hour and per day. The first two are short-lived
// (retention.go); the daily ones are kept as long as issues are.

// How an outgoing call can end.
const (
	OutgoingOK               = "ok"           // 1xx to 3xx
	OutgoingClientError      = "client_error" // 4xx except 429
	OutgoingRateLimited      = "rate_limited" // 429
	OutgoingServerError      = "server_error" // 5xx
	OutgoingTimedOut         = "timed_out"
	OutgoingConnectionFailed = "connection_failed"
)

// OutgoingOutcomes lists every outcome, for validation and filters.
var OutgoingOutcomes = []string{
	OutgoingOK, OutgoingClientError, OutgoingRateLimited, OutgoingServerError, OutgoingTimedOut, OutgoingConnectionFailed,
}

// What bounds the stored rows, whatever the apps send.
const (
	// OutgoingHostCap bounds the distinct hosts kept per project and day.
	// Past it, new hosts are counted under OutgoingOtherHost, so an app that
	// calls its customers' own domains can't grow the tables without limit.
	OutgoingHostCap = 200
	// OutgoingOtherHost is the host of calls past OutgoingHostCap.
	OutgoingOtherHost = "(other)"

	// OutgoingSampleCap bounds the samples kept per project, host and day:
	// this many failed calls and this many slow ones, so that neither kind
	// crowds out the other. Calls past it are still counted.
	OutgoingSampleCap = 100

	// OutgoingPeriod is the resolution of the short-lived totals.
	OutgoingPeriod = 5 * time.Minute
)

// NewOutgoingCount totals the calls one app made to one host in one period.
type NewOutgoingCount struct {
	Environment      string
	Host             string
	OK               int64
	ClientError      int64
	RateLimited      int64
	ServerError      int64
	TimedOut         int64
	ConnectionFailed int64
	TotalMs          int64
	MaxMs            int64
	Buckets          [jobBuckets]int64 // per duration bucket, see JobBucketBounds
	At               time.Time
}

// Calls is every counted call.
func (c NewOutgoingCount) Calls() int64 {
	return c.OK + c.ClientError + c.RateLimited + c.ServerError + c.TimedOut + c.ConnectionFailed
}

// add merges o into c.
func (c *NewOutgoingCount) add(o NewOutgoingCount) {
	c.OK += o.OK
	c.ClientError += o.ClientError
	c.RateLimited += o.RateLimited
	c.ServerError += o.ServerError
	c.TimedOut += o.TimedOut
	c.ConnectionFailed += o.ConnectionFailed
	c.TotalMs += o.TotalMs
	c.MaxMs = max(c.MaxMs, o.MaxMs)
	for i, n := range o.Buckets {
		c.Buckets[i] += n
	}
}

// NewOutgoingSample is one slow or failed call.
type NewOutgoingSample struct {
	Environment   string
	Release       string
	Method        string
	Host          string
	Path          string // a pattern such as /v1/customers/*
	Status        *int   // nil when the host didn't answer
	Outcome       string
	DurationMs    int64
	Origin        string // app/Services/XeroService.php:88, or empty
	CorrelationID string
	At            time.Time
}

// Failed reports whether the host failed, rather than being slow.
func (s NewOutgoingSample) Failed() bool {
	return s.Outcome == OutgoingServerError || s.Outcome == OutgoingTimedOut || s.Outcome == OutgoingConnectionFailed
}

// outgoingUpsert adds one total to a table whose time column is period or
// day.
func outgoingUpsert(table, timeColumn string) string {
	cols := []string{"calls", "ok", "client_error", "rate_limited", "server_error", "timed_out", "connection_failed", "total_ms"}
	for i := range jobBuckets {
		cols = append(cols, "d"+strconv.Itoa(i))
	}
	var sets strings.Builder
	for _, c := range cols {
		sets.WriteString(c + " = " + c + " + excluded." + c + ", ")
	}
	key := timeColumn + ", project_id, environment, host"
	return `INSERT INTO ` + table + ` (` + key + `, ` + strings.Join(cols, ", ") + `, max_ms)
	        VALUES (?, ?, ?, ?` + strings.Repeat(", ?", len(cols)+1) + `)
	        ON CONFLICT (` + key + `) DO UPDATE SET ` + sets.String() + `max_ms = MAX(max_ms, excluded.max_ms)`
}

var (
	outgoingPeriodUpsert = outgoingUpsert("app_outgoing_counts", "period")
	outgoingHourlyUpsert = outgoingUpsert("app_outgoing_hourly_counts", "hour")
	outgoingDailyUpsert  = outgoingUpsert("app_outgoing_daily_counts", "day")
)

// outgoingKey is one row of a totals table. at is a period, an hour or a
// day.
type outgoingKey struct {
	at        int64
	env, host string
}

// outgoingTotals adds up a batch's totals per row, in a stable order, so each
// row is written once.
type outgoingTotals struct {
	rows  map[outgoingKey]*NewOutgoingCount
	order []outgoingKey
}

func (t *outgoingTotals) add(k outgoingKey, c NewOutgoingCount) {
	if row := t.rows[k]; row != nil {
		row.add(c)
		return
	}
	if t.rows == nil {
		t.rows = map[outgoingKey]*NewOutgoingCount{}
	}
	t.rows[k] = &c
	t.order = append(t.order, k)
}

func (t *outgoingTotals) store(ctx context.Context, tx *sql.Tx, projectID int64, query string) error {
	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, k := range t.order {
		c := t.rows[k]
		args := []any{k.at, projectID, k.env, k.host,
			c.Calls(), c.OK, c.ClientError, c.RateLimited, c.ServerError, c.TimedOut, c.ConnectionFailed, c.TotalMs}
		for _, n := range c.Buckets {
			args = append(args, n)
		}
		if _, err := stmt.ExecContext(ctx, append(args, c.MaxMs)...); err != nil {
			return err
		}
	}
	return nil
}

// ingestOutgoing adds a batch's totals to the 5-minute, hourly and daily
// tables and keeps its samples, up to the daily cap.
func ingestOutgoing(ctx context.Context, tx *sql.Tx, projectID int64, counts []NewOutgoingCount, samples []NewOutgoingSample) error {
	if len(counts) == 0 && len(samples) == 0 {
		return nil
	}
	hosts := newNameCap(tx, projectID,
		`SELECT DISTINCT host FROM app_outgoing_daily_counts WHERE day = ? AND project_id = ?`, OutgoingHostCap, OutgoingOtherHost)

	var periods, hours, days outgoingTotals
	for _, c := range counts {
		at := c.At.UnixMilli()
		host, err := hosts.resolve(ctx, at/dayMs, c.Host)
		if err != nil {
			return fmt.Errorf("outgoing hosts: %w", err)
		}
		periods.add(outgoingKey{at - at%OutgoingPeriod.Milliseconds(), c.Environment, host}, c)
		hours.add(outgoingKey{at - at%hourMs, c.Environment, host}, c)
		days.add(outgoingKey{at / dayMs, c.Environment, host}, c)
	}
	if err := periods.store(ctx, tx, projectID, outgoingPeriodUpsert); err != nil {
		return fmt.Errorf("outgoing totals: %w", err)
	}
	if err := hours.store(ctx, tx, projectID, outgoingHourlyUpsert); err != nil {
		return fmt.Errorf("outgoing hourly totals: %w", err)
	}
	if err := days.store(ctx, tx, projectID, outgoingDailyUpsert); err != nil {
		return fmt.Errorf("outgoing daily totals: %w", err)
	}
	return ingestOutgoingSamples(ctx, tx, projectID, hosts, samples)
}

func ingestOutgoingSamples(ctx context.Context, tx *sql.Tx, projectID int64, hosts *nameCap, samples []NewOutgoingSample) error {
	type capKey struct {
		day    int64
		host   string
		failed bool
	}
	kept := map[capKey]int{}
	for _, s := range samples {
		at := s.At.UnixMilli()
		day := at / dayMs
		host, err := hosts.resolve(ctx, day, s.Host)
		if err != nil {
			return fmt.Errorf("outgoing hosts: %w", err)
		}
		key := capKey{day, host, s.Failed()}
		n, ok := kept[key]
		if !ok {
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM app_outgoing_samples
				  WHERE project_id = ? AND host = ? AND failed = ? AND occurred_at >= ? AND occurred_at < ?`,
				projectID, host, key.failed, day*dayMs, (day+1)*dayMs).Scan(&n); err != nil {
				return fmt.Errorf("count outgoing samples: %w", err)
			}
		}
		if n < OutgoingSampleCap {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO app_outgoing_samples (project_id, environment, release, method, host, path, status, outcome, failed,
				                                   duration_ms, correlation_id, occurred_at, origin)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				projectID, s.Environment, nullString(s.Release), s.Method, host, s.Path, nullInt(s.Status), s.Outcome, key.failed,
				s.DurationMs, nullString(s.CorrelationID), at, nullString(s.Origin)); err != nil {
				return fmt.Errorf("insert outgoing sample: %w", err)
			}
			n++
		}
		kept[key] = n
	}
	return nil
}
