package ingest

import (
	"fmt"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// maxQueueCount is the most jobs one queue may report.
const maxQueueCount = 1_000_000_000

// QueueSizeItem is what one of the app's queues held when it was asked.
// Only counts and a duration: nothing about the jobs themselves.
type QueueSizeItem struct {
	Timestamp  string `json:"timestamp"`
	Connection string `json:"connection"`
	Queue      string `json:"queue"`
	Pending    *int64 `json:"pending"`  // ready to run
	Delayed    *int64 `json:"delayed"`  // not due yet; absent when the app can't tell
	Reserved   *int64 `json:"reserved"` // being worked on, likewise
	// OldestWaitMs is how long the job at the front has been ready. Absent
	// when nothing waits, or when the queue driver can't tell.
	OldestWaitMs *int64 `json:"oldest_wait_ms"`
}

func (v *telemetryValidator) queueSize(i int, it QueueSizeItem, env string) store.NewQueueSize {
	at := func(f string) string { return fmt.Sprintf("queue_sizes[%d].%s", i, f) }
	q := store.NewQueueSize{
		Environment: env, Connection: it.Connection, Queue: it.Queue,
		Delayed: it.Delayed, Reserved: it.Reserved, OldestWaitMs: it.OldestWaitMs,
	}
	q.At = v.timestamp(at("timestamp"), it.Timestamp)
	for _, f := range []struct{ name, val string }{{"connection", it.Connection}, {"queue", it.Queue}} {
		if !printableToken(f.val, maxQueueNameLen) {
			v.fail(at(f.name), "must be 1 to %d printable characters without spaces", maxQueueNameLen)
		}
	}
	if it.Pending == nil {
		v.fail(at("pending"), "is required")
	} else {
		q.Pending = *it.Pending
	}
	for _, f := range []struct {
		name  string
		val   *int64
		limit int64
	}{
		{"pending", it.Pending, maxQueueCount}, {"delayed", it.Delayed, maxQueueCount}, {"reserved", it.Reserved, maxQueueCount},
		{"oldest_wait_ms", it.OldestWaitMs, maxJobWait.Milliseconds()},
	} {
		if f.val != nil {
			v.between(at(f.name), *f.val, f.limit)
		}
	}
	return q
}
