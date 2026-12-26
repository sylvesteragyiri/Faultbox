package testutil

import (
	"context"
	"fmt"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// SeedQueueWorkers fills in running workers that share a number of queues,
// ten each. Every third one is busy.
func SeedQueueWorkers(ctx context.Context, st *store.Store, projectID int64, workers, queues int) error {
	now := time.Now().UTC()
	b := store.TelemetryBatch{BatchID: NewEventID()}
	for i := range workers {
		w := store.NewQueueWorker{
			UUID: NewEventID(), Environment: "production", Host: fmt.Sprintf("worker-%d", i), PID: 1, Connection: "redis",
			State: store.WorkerIdle, Memory: 40 << 20, StartedAt: now.Add(-time.Hour), At: now,
		}
		for q := range 10 {
			w.Queues = append(w.Queues, fmt.Sprintf("queue-%d", (i*10+q)%queues+1))
		}
		if i%3 == 0 {
			w.State, w.Job, w.JobStarted = store.WorkerBusy, `App\Jobs\ImportOrders`, now.Add(-time.Minute)
		}
		b.QueueWorkers = append(b.QueueWorkers, w)
	}
	_, _, err := st.IngestTelemetry(ctx, projectID, b)
	return err
}
