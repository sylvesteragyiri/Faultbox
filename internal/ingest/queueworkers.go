package ingest

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

const (
	maxWorkerQueues  = 50
	maxWorkerPID     = 1 << 32
	maxWorkerMemory  = 1 << 42 // 4 TB
	maxWorkerTimeout = 1_000_000_000
)

// Laravel's names for why a worker stopped, such as max_time. New versions
// add some, so any plain word is accepted.
var workerReasonRe = regexp.MustCompile(`^[a-z_]{1,40}$`)

// QueueWorkerItem is a queue worker's report about itself. The job it runs is
// given by class only.
type QueueWorkerItem struct {
	ID           string   `json:"id"`
	Timestamp    string   `json:"timestamp"`
	Host         string   `json:"host"`
	PID          int64    `json:"pid"`
	Connection   string   `json:"connection"`
	Queues       []string `json:"queues"`
	State        string   `json:"state"`  // idle, busy or stopped
	Reason       string   `json:"reason"` // once stopped, when known
	Job          string   `json:"job"`    // while busy, like the next two
	JobStartedAt string   `json:"job_started_at"`
	// Timeout is after how many seconds Laravel ends the job; 0 for never.
	// Absent when the app can't tell.
	Timeout   *int64 `json:"timeout"`
	Memory    int64  `json:"memory"`
	Jobs      int64  `json:"jobs"` // finished since it started
	StartedAt string `json:"started_at"`
}

func (v *telemetryValidator) queueWorker(i int, it QueueWorkerItem, env string) store.NewQueueWorker {
	at := func(f string) string { return fmt.Sprintf("queue_workers[%d].%s", i, f) }
	w := store.NewQueueWorker{
		Environment: env, PID: it.PID, Connection: it.Connection, Queues: it.Queues, State: it.State, Memory: it.Memory, Jobs: it.Jobs,
	}
	w.UUID = v.id(at("id"), it.ID)
	w.At = v.timestamp(at("timestamp"), it.Timestamp)
	w.StartedAt = v.longAgo(at("started_at"), it.StartedAt)
	w.Host = v.octaneHost(at("host"), it.Host)
	v.between(at("pid"), it.PID, maxWorkerPID)
	v.between(at("memory"), it.Memory, maxWorkerMemory)
	v.between(at("jobs"), it.Jobs, maxCacheCount)
	if !printableToken(it.Connection, maxQueueNameLen) {
		v.fail(at("connection"), "must be 1 to %d printable characters without spaces", maxQueueNameLen)
	}
	if len(it.Queues) == 0 || len(it.Queues) > maxWorkerQueues {
		v.fail(at("queues"), "must list 1 to %d queues", maxWorkerQueues)
	}
	for _, q := range it.Queues {
		if !printableToken(q, maxQueueNameLen) || strings.Contains(q, ",") {
			v.fail(at("queues"), "must be names of 1 to %d printable characters without spaces or commas", maxQueueNameLen)
			break
		}
	}
	v.oneOf(at("state"), it.State, store.WorkerStates)
	switch it.State {
	case store.WorkerStopped:
		if it.Reason != "" && !workerReasonRe.MatchString(it.Reason) {
			v.fail(at("reason"), "must be lowercase letters and underscores (max 40 characters)")
		}
		w.Reason = it.Reason
	case store.WorkerBusy:
		w.Job = v.class(at("job"), it.Job, false)
		w.JobStarted = v.longAgo(at("job_started_at"), it.JobStartedAt)
		if it.Timeout != nil {
			v.between(at("timeout"), *it.Timeout, maxWorkerTimeout)
			d := time.Duration(min(max(*it.Timeout, 0), maxWorkerTimeout)) * time.Second
			w.Timeout = &d
		}
	}
	return w
}
