package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Queue workers: which ones are running, and whether every queue has one.
// Queue sizes tell that jobs aren't being picked up; this tells why. A worker
// reports once a minute, but can't while it runs a job, so before one that
// may take long it says how long that may be.

const (
	// MaxQueueWorkers is how many workers are kept per project, gone ones
	// included. A new one takes the place of the one that is longest gone.
	MaxQueueWorkers = 200

	// workerUnknownJob is how long a job may take that comes without a
	// timeout, because an older Laravel version didn't tell.
	workerUnknownJob = time.Hour

	// workerLongestJob limits every timeout, and stands in for having none:
	// a worker that was killed must be noticed some day.
	workerLongestJob = 24 * time.Hour

	// workerEndedFor is how long the page shows a worker that ended badly.
	workerEndedFor = time.Hour

	workerQueueDays = 7
)

// The states a worker reports.
const (
	WorkerIdle    = "idle"
	WorkerBusy    = "busy"
	WorkerStopped = "stopped"
)

// WorkerStates lists them.
var WorkerStates = []string{WorkerIdle, WorkerBusy, WorkerStopped}

// Workers stop all the time, for a deployment or --max-time. These reasons
// are worth a look.
const workerBadReasons = `('memory', 'memory_limit', 'timed_out', 'lost_connection', 'crashed')`

// NewQueueWorker is one worker's report about itself.
type NewQueueWorker struct {
	UUID        string
	Environment string
	Host        string
	PID         int64
	Connection  string
	Queues      []string
	State       string
	Reason      string // once stopped, when known
	Job         string // while busy
	JobStarted  time.Time
	Timeout     *time.Duration // the job's; nil when unknown, 0 for none
	Memory      int64
	Jobs        int64
	StartedAt   time.Time
	At          time.Time
}

// patience is for how long the worker may stay silent and still be running.
func (w NewQueueWorker) patience() time.Duration {
	switch w.State {
	case WorkerStopped:
		return 0
	case WorkerBusy:
		limit := workerUnknownJob
		if w.Timeout != nil {
			if limit = min(*w.Timeout, workerLongestJob); limit == 0 {
				limit = workerLongestJob
			}
		}
		return min(max(limit-w.At.Sub(w.JobStarted), 0), limit) + QueueFresh
	}
	return QueueFresh
}

func ingestQueueWorkers(ctx context.Context, tx *sql.Tx, projectID, now int64, workers []NewQueueWorker) error {
	for _, w := range workers {
		if err := ingestQueueWorker(ctx, tx, projectID, now, w); err != nil {
			return err
		}
	}
	return nil
}

func ingestQueueWorker(ctx context.Context, tx *sql.Tx, projectID, now int64, w NewQueueWorker) error {
	var jobStarted *int64
	if w.State == WorkerBusy {
		ms := w.JobStarted.UnixMilli()
		jobStarted = &ms
	}
	queues, expires := strings.Join(w.Queues, ","), now+w.patience().Milliseconds()

	var known bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_queue_workers WHERE project_id = ? AND uuid = ?)`, projectID, w.UUID).Scan(&known); err != nil {
		return fmt.Errorf("find queue worker: %w", err)
	}
	if known {
		// Reports can arrive out of order; the newest one counts.
		if _, err := tx.ExecContext(ctx,
			`UPDATE app_queue_workers SET state = ?, reason = ?, job = ?, job_started_at = ?, memory = ?, jobs = ?, active_at = ?, reported_at = ?, expires_at = ?
			  WHERE project_id = ? AND uuid = ? AND active_at <= ?`,
			w.State, w.Reason, w.Job, jobStarted, w.Memory, w.Jobs, w.At.UnixMilli(), now, expires, projectID, w.UUID, w.At.UnixMilli()); err != nil {
			return fmt.Errorf("store queue worker: %w", err)
		}
	} else {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM app_queue_workers WHERE project_id = ?`, projectID).Scan(&count); err != nil {
			return fmt.Errorf("count queue workers: %w", err)
		}
		stored := count < MaxQueueWorkers
		if !stored {
			res, err := tx.ExecContext(ctx, `DELETE FROM app_queue_workers WHERE id = (
				SELECT id FROM app_queue_workers WHERE project_id = ? AND expires_at <= ? ORDER BY expires_at, id LIMIT 1)`, projectID, now)
			if err != nil {
				return fmt.Errorf("make room for a queue worker: %w", err)
			}
			n, _ := res.RowsAffected()
			stored = n > 0
		}
		if stored {
			// A process ID is free again only when its process is gone, so a
			// killed worker needn't be waited for once a new one has its ID,
			// as in a container that restarts. Should two containers share a
			// name, the other worker is back with its next report.
			if w.PID > 0 && w.State != WorkerStopped {
				if _, err := tx.ExecContext(ctx, `UPDATE app_queue_workers SET expires_at = ?1
					 WHERE project_id = ?2 AND environment = ?3 AND host = ?4 AND pid = ?5 AND expires_at > ?1`, now, projectID, w.Environment, w.Host, w.PID); err != nil {
					return fmt.Errorf("replace queue worker: %w", err)
				}
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO app_queue_workers (project_id, uuid, environment, host, pid, connection, queues, state, reason, job, job_started_at, memory, jobs,
				   started_at, active_at, reported_at, expires_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				projectID, w.UUID, w.Environment, w.Host, w.PID, w.Connection, queues, w.State, w.Reason, w.Job, jobStarted, w.Memory, w.Jobs,
				w.StartedAt.UnixMilli(), w.At.UnixMilli(), now, expires); err != nil {
				return fmt.Errorf("store queue worker: %w", err)
			}
		}
	}

	onDemand := w.State == WorkerStopped && (w.Reason == "empty" || w.Reason == "empty_for")
	for _, queue := range w.Queues {
		// Queues past the limit aren't stored, but known ones are kept up to date.
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO app_worker_queues (project_id, environment, connection, queue, seen_at, on_demand)
			 SELECT ?1, ?2, ?3, ?4, ?5, ?6
			  WHERE EXISTS (SELECT 1 FROM app_worker_queues WHERE project_id = ?1 AND environment = ?2 AND connection = ?3 AND queue = ?4)
			     OR (SELECT COUNT(*) FROM app_worker_queues WHERE project_id = ?1) < ?7
			 ON CONFLICT (project_id, environment, connection, queue) DO UPDATE SET seen_at = excluded.seen_at, on_demand = excluded.on_demand`,
			projectID, w.Environment, w.Connection, queue, now, onDemand, MaxQueues); err != nil {
			return fmt.Errorf("store a worker's queue: %w", err)
		}
	}
	return nil
}

// QueueWorker is a worker and its last report.
type QueueWorker struct {
	ID          int64
	ProjectID   int64
	Environment string
	Host        string
	PID         int64
	Connection  string
	Queues      []string
	State       string
	Reason      string
	Job         string
	JobStarted  time.Time // zero unless busy
	Memory      int64
	Jobs        int64
	StartedAt   time.Time
	ReportedAt  time.Time
	EndedAt     time.Time // zero while it's running
}

// Running reports whether the worker is there, as far as can be known.
func (w QueueWorker) Running() bool { return w.EndedAt.IsZero() }

// Silent reports whether it went without a word: it was killed, or can't
// reach Faultbox.
func (w QueueWorker) Silent() bool { return !w.Running() && w.State != WorkerStopped }

// QueueWorkerTotals counts the running workers in scope.
type QueueWorkerTotals struct {
	Running int64
	Busy    int64
	Ended   int64 // badly, in the last hour
}

// QueueWorkers lists the running workers, those with the longest-running job
// first, then those that ended badly within the hour. It counts them all.
func (s *Store) QueueWorkers(ctx context.Context, sc TelemetryScope, limit int) ([]QueueWorker, QueueWorkerTotals, error) {
	var totals QueueWorkerTotals
	now := s.now()
	where, args := sc.where("expires_at", now.Add(-workerEndedFor).UnixMilli())
	//nolint:gosec // G202: where is built from constants
	query := `SELECT id, project_id, environment, host, pid, connection, queues, state, reason, job, COALESCE(job_started_at, 0), memory, jobs,
		          started_at, reported_at, expires_at, expires_at > ?1 AS running,
		          COUNT(*) FILTER (WHERE expires_at > ?1) OVER (), COUNT(*) FILTER (WHERE expires_at > ?1 AND state = 'busy') OVER (),
		          COUNT(*) FILTER (WHERE expires_at <= ?1) OVER ()
		   FROM app_queue_workers` + where + ` AND (state != 'stopped' OR reason IN ` + workerBadReasons + `)
		  ORDER BY running DESC, CASE WHEN expires_at > ?1 THEN state = 'idle' END, CASE WHEN expires_at > ?1 THEN job_started_at ELSE -expires_at END, host, pid, id LIMIT ?`
	rows, err := s.reader.QueryContext(ctx, query, append(append([]any{now.UnixMilli()}, args...), limit)...)
	if err != nil {
		return nil, totals, fmt.Errorf("list queue workers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []QueueWorker
	for rows.Next() {
		var (
			w                                      QueueWorker
			queues                                 string
			jobStarted, started, reported, expires int64
			running                                bool
		)
		if err := rows.Scan(&w.ID, &w.ProjectID, &w.Environment, &w.Host, &w.PID, &w.Connection, &queues, &w.State, &w.Reason, &w.Job, &jobStarted, &w.Memory, &w.Jobs,
			&started, &reported, &expires, &running, &totals.Running, &totals.Busy, &totals.Ended); err != nil {
			return nil, totals, err
		}
		w.Queues, w.StartedAt, w.ReportedAt = strings.Split(queues, ","), fromMs(started), fromMs(reported)
		if jobStarted > 0 {
			w.JobStarted = fromMs(jobStarted)
		}
		if !running {
			w.EndedAt = fromMs(expires)
		}
		out = append(out, w)
	}
	return out, totals, rows.Err()
}

// WorkerQueue is a queue that has a worker, or had one in the last week.
type WorkerQueue struct {
	ID          int64
	ProjectID   int64
	Environment string
	Connection  string
	Queue       string
	Workers     int // running
	Busy        int
	SeenAt      time.Time // the last report of any of its workers
	OnDemand    bool      // its workers stop when the queue is empty, so having none is normal
}

// Unattended reports whether the queue lacks a worker it should have.
func (q WorkerQueue) Unattended() bool { return q.Workers == 0 && !q.OnDemand }

// WorkerQueues lists the queues workers listen to, and how many do.
func (s *Store) WorkerQueues(ctx context.Context, sc TelemetryScope) ([]WorkerQueue, error) {
	where, args := sc.whereOn("q.", "seen_at", 0)
	//nolint:gosec // G202: where is built from constants
	query := `SELECT q.id, q.project_id, q.environment, q.connection, q.queue, q.seen_at, q.on_demand,
		          COUNT(w.id), COUNT(w.id) FILTER (WHERE w.state = 'busy')
		   FROM app_worker_queues q
		   LEFT JOIN app_queue_workers w ON w.project_id = q.project_id AND w.environment = q.environment AND w.connection = q.connection
		        AND w.expires_at > ?1 AND instr(',' || w.queues || ',', ',' || q.queue || ',') > 0` + where + `
		  GROUP BY q.id ORDER BY q.queue, q.connection, q.id`
	rows, err := s.reader.QueryContext(ctx, query, append([]any{s.nowMs()}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("list the workers' queues: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []WorkerQueue
	for rows.Next() {
		var (
			q    WorkerQueue
			seen int64
		)
		if err := rows.Scan(&q.ID, &q.ProjectID, &q.Environment, &q.Connection, &q.Queue, &seen, &q.OnDemand, &q.Workers, &q.Busy); err != nil {
			return nil, err
		}
		q.SeenAt = fromMs(seen)
		out = append(out, q)
	}
	return out, rows.Err()
}

// ---- alerts ----

// WorkerAlertKey identifies what a channel was alerted about.
type WorkerAlertKey struct {
	ChannelID int64
	QueueID   int64 // a WorkerQueue's
}

// WorkerAlert is the state of one alert.
type WorkerAlert struct {
	WorkerAlertKey
	Active    bool // no worker is back yet
	AlertedAt time.Time
}

// WorkerAlerts returns every stored alert state.
func (s *Store) WorkerAlerts(ctx context.Context) ([]WorkerAlert, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT channel_id, queue_id, active, alerted_at FROM worker_alerts`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []WorkerAlert
	for rows.Next() {
		var (
			a  WorkerAlert
			at int64
		)
		if err := rows.Scan(&a.ChannelID, &a.QueueID, &a.Active, &at); err != nil {
			return nil, err
		}
		a.AlertedAt = fromMs(at)
		out = append(out, a)
	}
	return out, rows.Err()
}

// SaveWorkerAlert stores an alert's state.
func (s *Store) SaveWorkerAlert(ctx context.Context, a WorkerAlert) error {
	_, err := s.writer.ExecContext(ctx,
		`INSERT INTO worker_alerts (channel_id, queue_id, active, alerted_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT (channel_id, queue_id) DO UPDATE SET active = excluded.active, alerted_at = excluded.alerted_at`,
		a.ChannelID, a.QueueID, a.Active, a.AlertedAt.UnixMilli())
	return err
}

// DeleteWorkerAlert forgets an alert.
func (s *Store) DeleteWorkerAlert(ctx context.Context, k WorkerAlertKey) error {
	_, err := s.writer.ExecContext(ctx, `DELETE FROM worker_alerts WHERE channel_id = ? AND queue_id = ?`, k.ChannelID, k.QueueID)
	return err
}
