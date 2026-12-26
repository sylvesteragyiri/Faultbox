package dashboard

import (
	"context"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

const (
	workerLimit = 50

	// A queue is briefly without a worker whenever one restarts.
	unattendedAfter = time.Minute
	unattendedLimit = 5
)

// Why a worker ended, for the ones the Jobs page keeps for an hour.
var workerEnds = map[string]struct{ label, title string }{
	"memory":          {"Memory limit", "It used more than --memory allows, so Laravel stopped it"},
	"memory_limit":    {"Out of memory", "It ran into PHP's memory_limit"},
	"timed_out":       {"Job timed out", "Laravel ends the worker when a job runs past its timeout"},
	"lost_connection": {"Lost connection", "It lost its connection to the database or Redis"},
	"crashed":         {"Crashed", "A fatal error, or a job that called exit()"},
}

// workerRow is one queue worker, running or recently ended.
type workerRow struct {
	store.QueueWorker
	ProjectName string
	Up          string // for how long it has been running
	JobFor      string // for how long its job has
	End, EndTip string
}

// Total is how many workers can be listed.
func (v workerView) Total() int64 { return v.Totals.Running + v.Totals.Ended }

// workerView is what the Jobs page tells about workers.
type workerView struct {
	Rows       []workerRow
	Totals     store.QueueWorkerTotals
	Known      bool          // some worker has ever reported
	Apps       bool          // the rows are from several apps or environments
	Unattended []workerQueue // the first few queues without a worker
	More       int           // how many further ones
	byQueue    map[workerQueueKey]store.WorkerQueue
	reporting  map[workerQueueKey]bool // apps whose workers report
}

type workerQueue struct {
	store.WorkerQueue
	ProjectName string
}

type workerQueueKey struct {
	projectID                      int64
	environment, connection, queue string
}

// queueWorkers is who works on a queue. Without a report from any of the
// app's workers it's unknown (nil), not zero.
func (v workerView) queueWorkers(q store.QueueSize) *store.WorkerQueue {
	if !v.reporting[workerQueueKey{projectID: q.ProjectID, environment: q.Environment}] {
		return nil
	}
	w := v.byQueue[workerQueueKey{q.ProjectID, q.Environment, q.Connection, q.Queue}]
	return &w
}

func (h *Handler) workers(ctx context.Context, sc store.TelemetryScope, names map[int64]string, limit int) (workerView, error) {
	v := workerView{byQueue: map[workerQueueKey]store.WorkerQueue{}, reporting: map[workerQueueKey]bool{}}
	queues, err := h.store.WorkerQueues(ctx, sc)
	if err != nil || len(queues) == 0 {
		return v, err
	}
	v.Known = true
	now := h.store.Now()
	for _, q := range queues {
		v.byQueue[workerQueueKey{q.ProjectID, q.Environment, q.Connection, q.Queue}] = q
		v.reporting[workerQueueKey{projectID: q.ProjectID, environment: q.Environment}] = true
		if q.Unattended() && now.Sub(q.SeenAt) >= unattendedAfter {
			if len(v.Unattended) < unattendedLimit {
				v.Unattended = append(v.Unattended, workerQueue{q, names[q.ProjectID]})
			} else {
				v.More++
			}
		}
	}
	workers, totals, err := h.store.QueueWorkers(ctx, sc, limit)
	if err != nil {
		return v, err
	}
	v.Totals = totals
	for _, w := range workers {
		v.Apps = v.Apps || w.ProjectID != workers[0].ProjectID || w.Environment != workers[0].Environment
		row := workerRow{QueueWorker: w, ProjectName: names[w.ProjectID]}
		switch {
		case w.Running():
			up := now.Sub(w.StartedAt)
			if up >= time.Minute {
				up = up.Truncate(time.Minute)
			}
			row.Up = uptimeText(int64(max(up, 0).Seconds()))
			if !w.JobStarted.IsZero() {
				ms := max(now.Sub(w.JobStarted), 0).Milliseconds()
				row.JobFor = waitText(&ms)
			}
		case w.Silent():
			row.End, row.EndTip = "Went silent", "It stopped reporting without a word: it was killed, or can't reach Faultbox"
		default:
			end := workerEnds[w.Reason]
			row.End, row.EndTip = end.label, end.title
		}
		v.Rows = append(v.Rows, row)
	}
	return v, nil
}
