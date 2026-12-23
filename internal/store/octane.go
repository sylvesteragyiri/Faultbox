package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Octane runtime health: the long-lived workers of Laravel Octane apps. The
// SDK reports on all of an app's workers once a minute. A report repeats what
// is still true (a worker is idle, a request is still running), so rows are
// updated, and the hourly counters only count changes.

// Worker states.
const (
	OctaneIdle    = "idle"
	OctaneBusy    = "busy"
	OctaneStopped = "stopped" // cleanly, such as after --max-requests
	OctaneCrashed = "crashed"
)

// How a request ended.
const (
	OctaneRunning    = "running"
	OctaneCompleted  = "completed"
	OctaneClientGone = "client_gone" // a stream whose browser had left
	OctaneLifetime   = "lifetime"    // a stream that reached its lifetime cap
	OctaneError      = "error"
)

// Accepted values, for validation.
var (
	OctaneStates  = []string{OctaneIdle, OctaneBusy, OctaneStopped, OctaneCrashed}
	OctaneReasons = []string{"memory_limit", "timeout", "fatal_error", "exit", "killed"}
	OctaneEnds    = []string{OctaneRunning, OctaneCompleted, OctaneClientGone, OctaneLifetime, OctaneError, OctaneCrashed}
)

const (
	// OctaneHostCap bounds the hosts kept per project and day: containers
	// get a new host name with every deploy.
	OctaneHostCap = 100
	// OctaneOtherHost counts the hosts beyond the cap.
	OctaneOtherHost = "(other)"

	// OctaneFresh is how long a report describes the present. The SDK sends
	// one a minute.
	OctaneFresh = 3 * time.Minute

	// A leak is at least octaneLeakRate bytes per 1,000 requests, over the
	// last octaneLeakSamples samples and still in the newer half of them,
	// and at least octaneLeakGrowth in all.
	octaneLeakRate       = 5 << 20
	octaneLeakGrowth     = 5 << 20
	octaneLeakSamples    = 60
	octaneLeakMinSamples = 8
	// A new worker loads classes and fills its caches: growth in its first
	// requests says nothing.
	octaneWarmUp = 100
)

// NewOctaneWorker is one worker in a report.
type NewOctaneWorker struct {
	UUID      string
	Host      string
	State     string
	Reason    string
	StartedAt time.Time
	ActiveAt  time.Time
	Requests  int64
	Streams   int64
	Memory    int64
}

// NewOctaneSample is a worker's memory after a request.
type NewOctaneSample struct {
	WorkerUUID string
	At         time.Time
	Memory     int64
	Requests   int64
}

// NewOctaneRequest is a request that ran past its threshold or crashed.
type NewOctaneRequest struct {
	UUID       string
	WorkerUUID string
	Host       string
	Method     string
	Route      string
	UserID     string
	Stream     bool
	Stuck      bool
	End        string
	StartedAt  time.Time
	DurationMs int64
}

// NewOctaneSaturation counts one host's workers at one moment.
type NewOctaneSaturation struct {
	Host  string
	At    time.Time
	Busy  int64
	Total int64
}

// NewOctaneReport is the Octane part of a telemetry batch.
type NewOctaneReport struct {
	Environment string
	Workers     []NewOctaneWorker
	Samples     []NewOctaneSample
	Requests    []NewOctaneRequest
	Saturation  []NewOctaneSaturation
}

type octaneHour struct {
	hour int64
	host string
}

type octaneCounts struct {
	busy, workers, saturated, starts, stops, crashes, stuck, abandoned, memory int64
}

// octaneIngest stores one report.
type octaneIngest struct {
	tx        *sql.Tx
	projectID int64
	env       string
	now       int64
	hosts     *nameCap
	hours     map[octaneHour]*octaneCounts
	order     []octaneHour
}

func ingestOctane(ctx context.Context, tx *sql.Tx, projectID, now int64, r *NewOctaneReport) error {
	if r == nil {
		return nil
	}
	in := &octaneIngest{
		tx: tx, projectID: projectID, env: r.Environment, now: now, hours: map[octaneHour]*octaneCounts{},
		hosts: newNameCap(tx, projectID, `SELECT DISTINCT host FROM octane_hosts WHERE reported_at / 86400000 = ? AND project_id = ?`,
			OctaneHostCap, OctaneOtherHost),
	}
	for _, s := range r.Saturation {
		if err := in.saturation(ctx, s); err != nil {
			return fmt.Errorf("octane saturation: %w", err)
		}
	}
	ids := map[string]int64{}
	for _, w := range r.Workers {
		id, err := in.worker(ctx, w)
		if err != nil {
			return fmt.Errorf("octane worker: %w", err)
		}
		ids[w.UUID] = id
	}
	if err := in.samples(ctx, r.Samples, ids); err != nil {
		return fmt.Errorf("octane samples: %w", err)
	}
	for _, q := range r.Requests {
		if err := in.request(ctx, q); err != nil {
			return fmt.Errorf("octane request: %w", err)
		}
	}
	if err := in.storeHours(ctx); err != nil {
		return fmt.Errorf("octane hourly counts: %w", err)
	}
	return nil
}

func (in *octaneIngest) host(ctx context.Context, name string) (string, error) {
	return in.hosts.resolve(ctx, in.now/dayMs, name)
}

func (in *octaneIngest) hour(at int64, host string) *octaneCounts {
	k := octaneHour{at - at%hourMs, host}
	c := in.hours[k]
	if c == nil {
		c = &octaneCounts{}
		in.hours[k] = c
		in.order = append(in.order, k)
	}
	return c
}

func (in *octaneIngest) saturation(ctx context.Context, s NewOctaneSaturation) error {
	host, err := in.host(ctx, s.Host)
	if err != nil {
		return err
	}
	c := in.hour(s.At.UnixMilli(), host)
	c.busy, c.workers = max(c.busy, s.Busy), max(c.workers, s.Total)
	var since any
	if s.Busy >= s.Total {
		c.saturated++
		since = in.now
	}
	_, err = in.tx.ExecContext(ctx,
		`INSERT INTO octane_hosts (project_id, environment, host, reported_at, busy, total, saturated_since) VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (project_id, environment, host) DO UPDATE SET
		   saturated_since = CASE WHEN excluded.saturated_since IS NULL THEN NULL
		                          WHEN reported_at >= ? THEN COALESCE(saturated_since, excluded.saturated_since)
		                          ELSE excluded.saturated_since END,
		   reported_at = excluded.reported_at, busy = excluded.busy, total = excluded.total`,
		in.projectID, in.env, host, in.now, s.Busy, s.Total, since, in.now-OctaneFresh.Milliseconds())
	return err
}

func octaneEnded(state string) bool { return state == OctaneStopped || state == OctaneCrashed }

func (in *octaneIngest) worker(ctx context.Context, w NewOctaneWorker) (int64, error) {
	host, err := in.host(ctx, w.Host)
	if err != nil {
		return 0, err
	}
	var (
		id    int64
		state string
	)
	err = in.tx.QueryRowContext(ctx, `SELECT id, state FROM octane_workers WHERE project_id = ? AND uuid = ?`, in.projectID, w.UUID).Scan(&id, &state)
	started, active := w.StartedAt.UnixMilli(), w.ActiveAt.UnixMilli()
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := in.tx.ExecContext(ctx,
			`INSERT INTO octane_workers (project_id, environment, host, uuid, state, reason, started_at, active_at, reported_at, requests, streams, memory)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.projectID, in.env, host, w.UUID, w.State, nullString(w.Reason), started, active, in.now, w.Requests, w.Streams, w.Memory)
		if err != nil {
			return 0, err
		}
		if id, err = res.LastInsertId(); err != nil {
			return 0, err
		}
		if started > in.now-dayMs { // older ones were already running when reporting began
			in.hour(started, host).starts++
		}
	case err != nil:
		return 0, err
	case octaneEnded(state):
		return id, nil // a late report can't revive it
	default:
		if _, err := in.tx.ExecContext(ctx,
			`UPDATE octane_workers SET state = ?, reason = ?, active_at = ?, reported_at = ?, requests = ?, streams = ?, memory = ? WHERE id = ?`,
			w.State, nullString(w.Reason), active, in.now, w.Requests, w.Streams, w.Memory, id); err != nil {
			return 0, err
		}
	}
	at := in.now
	if octaneEnded(w.State) {
		at = active
	}
	c := in.hour(at, host)
	c.memory = max(c.memory, w.Memory)
	switch w.State {
	case OctaneStopped:
		c.stops++
	case OctaneCrashed:
		c.crashes++
	}
	return id, nil
}

// samples stores memory samples and looks for a leak in each worker that has
// new ones. It reads at most octaneLeakSamples rows per worker, by primary key.
func (in *octaneIngest) samples(ctx context.Context, samples []NewOctaneSample, ids map[string]int64) error {
	var changed []int64
	for _, s := range samples {
		id, ok := ids[s.WorkerUUID]
		if !ok {
			err := in.tx.QueryRowContext(ctx, `SELECT id FROM octane_workers WHERE project_id = ? AND uuid = ?`, in.projectID, s.WorkerUUID).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			ids[s.WorkerUUID] = id
		}
		if _, err := in.tx.ExecContext(ctx,
			`INSERT INTO octane_samples (worker_id, sampled_at, memory, requests) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			id, s.At.UnixMilli(), s.Memory, s.Requests); err != nil {
			return err
		}
		if !slices.Contains(changed, id) {
			changed = append(changed, id)
		}
	}
	for _, id := range changed {
		points, err := in.points(ctx, id)
		if err != nil {
			return err
		}
		if _, err := in.tx.ExecContext(ctx, `UPDATE octane_workers SET leak = ? WHERE id = ?`, OctaneLeak(points), id); err != nil {
			return err
		}
	}
	return nil
}

func (in *octaneIngest) points(ctx context.Context, worker int64) ([]OctanePoint, error) {
	rows, err := in.tx.QueryContext(ctx,
		`SELECT requests, memory FROM octane_samples WHERE worker_id = ? ORDER BY sampled_at DESC LIMIT ?`, worker, octaneLeakSamples)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OctanePoint
	for rows.Next() {
		var p OctanePoint
		if err := rows.Scan(&p.Requests, &p.Memory); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	slices.Reverse(out)
	return out, rows.Err()
}

func (in *octaneIngest) request(ctx context.Context, q NewOctaneRequest) error {
	host, err := in.host(ctx, q.Host)
	if err != nil {
		return err
	}
	var (
		wasStuck bool
		end      string
	)
	err = in.tx.QueryRowContext(ctx, `SELECT stuck, ended FROM octane_requests WHERE project_id = ? AND uuid = ?`, in.projectID, q.UUID).Scan(&wasStuck, &end)
	known := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if known && end != OctaneRunning {
		return nil // reported twice
	}
	started := q.StartedAt.UnixMilli()
	if _, err := in.tx.ExecContext(ctx,
		`INSERT INTO octane_requests (project_id, environment, host, uuid, worker_uuid, method, route, user_id, stream, stuck, ended, started_at, duration_ms, reported_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (project_id, uuid) DO UPDATE SET route = excluded.route, user_id = excluded.user_id, stream = excluded.stream,
		   stuck = MAX(stuck, excluded.stuck), ended = excluded.ended, duration_ms = excluded.duration_ms, reported_at = excluded.reported_at`,
		in.projectID, in.env, host, q.UUID, q.WorkerUUID, q.Method, q.Route, nullString(q.UserID), q.Stream, q.Stuck, q.End,
		started, q.DurationMs, in.now); err != nil {
		return err
	}
	c := in.hour(in.now, host)
	if q.Stuck && !wasStuck {
		c.stuck++
	}
	if q.Stuck && q.Stream && q.End == OctaneClientGone {
		c.abandoned++
	}
	return nil
}

func (in *octaneIngest) storeHours(ctx context.Context) error {
	for _, k := range in.order {
		c := in.hours[k]
		if _, err := in.tx.ExecContext(ctx,
			`INSERT INTO octane_hourly_counts (hour, project_id, environment, host, max_busy, max_workers, saturated, starts, stops, crashes, stuck, abandoned, max_memory)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (hour, project_id, environment, host) DO UPDATE SET
			   max_busy = MAX(max_busy, excluded.max_busy), max_workers = MAX(max_workers, excluded.max_workers),
			   saturated = saturated + excluded.saturated, starts = starts + excluded.starts, stops = stops + excluded.stops,
			   crashes = crashes + excluded.crashes, stuck = stuck + excluded.stuck, abandoned = abandoned + excluded.abandoned,
			   max_memory = MAX(max_memory, excluded.max_memory)`,
			k.hour, in.projectID, in.env, k.host, c.busy, c.workers, c.saturated, c.starts, c.stops, c.crashes, c.stuck, c.abandoned, c.memory); err != nil {
			return err
		}
	}
	return nil
}

// ---- leaks ----

// OctanePoint is a worker's memory after it had served Requests requests.
type OctanePoint struct {
	Requests int64
	Memory   int64
}

// OctaneLeak returns how many bytes a worker gains per 1,000 requests when
// its memory looks like a leak, otherwise 0. Points are oldest first. Memory
// that grew while caches warmed up and then levelled off isn't a leak, so
// the newer half has to climb as fast as the limit too.
func OctaneLeak(points []OctanePoint) int64 {
	for len(points) > 0 && points[0].Requests < octaneWarmUp {
		points = points[1:]
	}
	n := len(points)
	if n < octaneLeakMinSamples || points[n-1].Memory-points[0].Memory < octaneLeakGrowth {
		return 0
	}
	rate := octaneSlope(points)
	if rate < octaneLeakRate || octaneSlope(points[n/2:]) < octaneLeakRate {
		return 0
	}
	return int64(rate)
}

// octaneSlope fits a line through the points: bytes per 1,000 requests.
func octaneSlope(points []OctanePoint) float64 {
	var sx, sy float64
	for _, p := range points {
		sx += float64(p.Requests)
		sy += float64(p.Memory)
	}
	n := float64(len(points))
	mx, my := sx/n, sy/n
	var xy, xx float64
	for _, p := range points {
		dx := float64(p.Requests) - mx
		xy += dx * (float64(p.Memory) - my)
		xx += dx * dx
	}
	if xx == 0 {
		return 0
	}
	return xy / xx * 1000
}
