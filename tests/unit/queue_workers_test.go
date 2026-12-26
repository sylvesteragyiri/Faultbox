package unit

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
)

func TestQueueWorkerValidation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	num := func(n int64) *int64 { return &n }
	valid := func() ingest.QueueWorkerItem {
		return ingest.QueueWorkerItem{
			ID: "01900000-0000-7000-8000-000000000002", Timestamp: now.Format(time.RFC3339), Host: "3f9c2a71b0de", PID: 1,
			Connection: "redis", Queues: []string{"default", "webhooks"}, State: "busy", Job: `App\Jobs\ImportOrders`,
			JobStartedAt: now.Add(-time.Minute).Format(time.RFC3339), Timeout: num(3600), Memory: 40 << 20, Jobs: 12,
			StartedAt: now.Add(-time.Hour).Format(time.RFC3339),
		}
	}
	validate := func(items ...ingest.QueueWorkerItem) error {
		_, err := ingest.ValidateTelemetry(&ingest.TelemetryBatch{
			BatchID: "01900000-0000-7000-8000-000000000001", Environment: "production", QueueWorkers: items,
		}, nil, now)
		return err
	}
	for name, edit := range map[string]func(*ingest.QueueWorkerItem){
		"busy":            func(*ingest.QueueWorkerItem) {},
		"unknown timeout": func(w *ingest.QueueWorkerItem) { w.Timeout = nil },
		"idle":            func(w *ingest.QueueWorkerItem) { w.State, w.Job, w.JobStartedAt, w.Timeout = "idle", "", "", nil },
		"stopped":         func(w *ingest.QueueWorkerItem) { w.State, w.Reason = "stopped", "a_reason_from_the_future" },
		"stopped, no why": func(w *ingest.QueueWorkerItem) { w.State = "stopped" },
	} {
		w := valid()
		edit(&w)
		if err := validate(w); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, edit := range map[string]func(*ingest.QueueWorkerItem){
		"id":             func(w *ingest.QueueWorkerItem) { w.ID = "worker-1" },
		"timestamp":      func(w *ingest.QueueWorkerItem) { w.Timestamp = "" },
		"started_at":     func(w *ingest.QueueWorkerItem) { w.StartedAt = "yesterday" },
		"host":           func(w *ingest.QueueWorkerItem) { w.Host = "Jane's laptop" },
		"pid":            func(w *ingest.QueueWorkerItem) { w.PID = -1 },
		"connection":     func(w *ingest.QueueWorkerItem) { w.Connection = "" },
		"queues":         func(w *ingest.QueueWorkerItem) { w.Queues = nil },
		"queues ":        func(w *ingest.QueueWorkerItem) { w.Queues = []string{"default,webhooks"} },
		"queues  ":       func(w *ingest.QueueWorkerItem) { w.Queues = make([]string, 51) },
		"state":          func(w *ingest.QueueWorkerItem) { w.State = "asleep" },
		"reason":         func(w *ingest.QueueWorkerItem) { w.State, w.Reason = "stopped", "Password was hunter2" },
		"job":            func(w *ingest.QueueWorkerItem) { w.Job = "Import for jane@example.com" },
		"job_started_at": func(w *ingest.QueueWorkerItem) { w.JobStartedAt = "" },
		"timeout":        func(w *ingest.QueueWorkerItem) { w.Timeout = num(-1) },
		"memory":         func(w *ingest.QueueWorkerItem) { w.Memory = -1 },
		"jobs":           func(w *ingest.QueueWorkerItem) { w.Jobs = -1 },
	} {
		w := valid()
		edit(&w)
		if err := validate(valid(), w); err == nil || !strings.Contains(fmt.Sprint(err), "queue_workers[1]."+strings.TrimSpace(name)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
