package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// TimeBreakdown is what one request or job run spent its time on. What its
// queries and calls leave is the app's own code. A count is nil when the app
// doesn't monitor that part, which isn't the same as none.
type TimeBreakdown struct {
	Action  string          `json:"action,omitempty"` // the controller and method, for a request
	Queries *int64          `json:"queries,omitempty"`
	QueryUs *int64          `json:"query_us,omitempty"`
	Calls   *int64          `json:"calls,omitempty"`   // to other services
	CallUs  *int64          `json:"call_us,omitempty"` // calls made at the same time count once
	Parts   []BreakdownPart `json:"parts,omitempty"`   // the slowest queries, then the slowest calls
}

// The two kinds of part.
const (
	PartQuery = "query"
	PartCall  = "call"
)

// BreakdownPart is one statement, or one call to a host and path, with all
// its repeats in the same request or run.
type BreakdownPart struct {
	Kind   string `json:"kind"`
	Times  int64  `json:"times"`
	Us     int64  `json:"us"`               // of every repeat together
	Origin string `json:"origin,omitempty"` // app/Services/XeroService.php:88
	// StartUs is when it first started, counted from the first step of the
	// request or run. An older SDK doesn't send it.
	StartUs *int64 `json:"start_us,omitempty"`
	// Of a query.
	Connection string `json:"connection,omitempty"`
	SQL        string `json:"sql,omitempty"` // without its values
	// Of a call.
	Method string `json:"method,omitempty"`
	Host   string `json:"host,omitempty"`
	Path   string `json:"path,omitempty"` // a pattern such as /v1/customers/*
	Failed int64  `json:"failed,omitempty"`
}

// What bounds the job runs that keep a breakdown a day. Requests need no
// bounds of their own: only examples have one, and those are capped.
const (
	// JobBreakdownCap is per job class, for slow runs and again for
	// unsuccessful ones.
	JobBreakdownCap        = 20
	JobBreakdownProjectCap = 1000 // likewise
)

// encodeBreakdown gives the column's value, NULL without a breakdown.
func encodeBreakdown(b *TimeBreakdown) (any, error) {
	if b == nil {
		return nil, nil
	}
	out, err := json.Marshal(b)
	if err != nil {
		return nil, fmt.Errorf("encode breakdown: %w", err)
	}
	return string(out), nil
}

func decodeBreakdown(s sql.NullString) (*TimeBreakdown, error) {
	if !s.Valid {
		return nil, nil
	}
	var b TimeBreakdown
	if err := json.Unmarshal([]byte(s.String), &b); err != nil {
		return nil, fmt.Errorf("decode breakdown: %w", err)
	}
	return &b, nil
}

// jobBreakdowns counts the runs that keep a breakdown, per day. The count so
// far is only read when a batch has one.
type jobBreakdowns struct {
	tx        *sql.Tx
	projectID int64
	days      map[int64]map[jobBreakdownKey]int
}

type jobBreakdownKey struct {
	job       string // "" for the whole project
	succeeded bool
}

// allow reports whether one more run of a job may keep its breakdown, and
// counts it.
func (c *jobBreakdowns) allow(ctx context.Context, day int64, job string, succeeded bool) (bool, error) {
	kept, ok := c.days[day]
	if !ok {
		kept = map[jobBreakdownKey]int{}
		rows, err := c.tx.QueryContext(ctx,
			`SELECT job_name, outcome = 'succeeded', COUNT(*) FROM queue_job_runs
			  WHERE breakdown IS NOT NULL AND project_id = ? AND finished_at >= ? AND finished_at < ? GROUP BY 1, 2`,
			c.projectID, day*dayMs, (day+1)*dayMs)
		if err != nil {
			return false, fmt.Errorf("count breakdowns: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				k jobBreakdownKey
				n int
			)
			if err := rows.Scan(&k.job, &k.succeeded, &n); err != nil {
				return false, fmt.Errorf("count breakdowns: %w", err)
			}
			kept[k] = n
			kept[jobBreakdownKey{succeeded: k.succeeded}] += n
		}
		if err := rows.Err(); err != nil {
			return false, fmt.Errorf("count breakdowns: %w", err)
		}
		c.days[day] = kept
	}
	ofJob, ofProject := jobBreakdownKey{job, succeeded}, jobBreakdownKey{succeeded: succeeded}
	if kept[ofJob] >= JobBreakdownCap || kept[ofProject] >= JobBreakdownProjectCap {
		return false, nil
	}
	kept[ofJob]++
	kept[ofProject]++
	return true, nil
}

// PartOf is the request or job run a slow query or call was part of, if that
// one was kept with a breakdown. At most one is set.
type PartOf struct {
	RequestID int64 // an example request
	JobRunID  int64
}

// partOfColumns finds PartOf for a row s with a correlation ID: that of the
// request, or the ID of the job run. One index lookup each, through the
// partial indexes, for at most a page of rows.
const partOfColumns = `
	COALESCE((SELECT b.id FROM app_request_samples b
	  WHERE b.breakdown IS NOT NULL AND b.correlation_id = s.correlation_id AND +b.project_id = s.project_id
	  ORDER BY b.id DESC LIMIT 1), 0),
	COALESCE((SELECT b.id FROM queue_job_runs b
	  WHERE b.breakdown IS NOT NULL AND b.uuid = s.correlation_id AND +b.project_id = s.project_id
	  ORDER BY b.id DESC LIMIT 1), 0)`

// RequestExample returns one example request with its breakdown, which is nil
// if the app didn't send one.
func (s *Store) RequestExample(ctx context.Context, id int64) (RequestSample, *TimeBreakdown, error) {
	var (
		r         = RequestSample{ID: id}
		at        int64
		issue     sql.NullInt64
		breakdown sql.NullString
	)
	err := s.reader.QueryRowContext(ctx, `SELECT `+requestSampleColumns+`, s.breakdown FROM app_request_samples s WHERE s.id = ?`, id).Scan(
		&r.ID, &r.ProjectID, &r.Environment, &r.Release, &r.Method, &r.Route, &r.Status, &r.Kind, &r.DurationMs, &r.CorrelationID, &at, &issue, &breakdown)
	if errors.Is(err, sql.ErrNoRows) {
		return r, nil, ErrNotFound
	}
	if err != nil {
		return r, nil, fmt.Errorf("example request: %w", err)
	}
	r.At, r.IssueID = fromMs(at), issue.Int64
	b, err := decodeBreakdown(breakdown)
	return r, b, err
}

// JobRun returns one attempt of a job with its breakdown, which is nil if it
// has none.
func (s *Store) JobRun(ctx context.Context, id int64) (JobRun, *TimeBreakdown, error) {
	var breakdown sql.NullString
	row := s.reader.QueryRowContext(ctx, `SELECT `+jobRunColumns+`, r.breakdown FROM queue_job_runs r WHERE r.id = ?`, id)
	r, err := scanJobRun(row, &breakdown)
	if errors.Is(err, sql.ErrNoRows) {
		return r, nil, ErrNotFound
	}
	if err != nil {
		return r, nil, fmt.Errorf("job run: %w", err)
	}
	b, err := decodeBreakdown(breakdown)
	return r, b, err
}
