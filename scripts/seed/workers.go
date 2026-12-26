package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Queue worker demo data: the containers that work on the demo projects'
// queues, as they are now. It goes with the queue sizes (queues.go): the
// worker of the Billing Worker's integrations queue ran out of memory when
// its jobs started to pile up, and nothing restarted it. The Marketing Site's
// workers do run, although its scheduler doesn't.
//
// Workers have fixed IDs, so that seeding again updates them.

// demoWorker is one container that runs queue:work.
type demoWorker struct {
	id, host, connection string
	queues               []string
	timeout              time.Duration
	up                   time.Duration // when seeding starts
	memoryMB             int64
	perMinute            int64 // jobs
	job                  string
	jobFor               time.Duration // when seeding starts; 0 for a job now and then
	stopped              bool          // when its queue stopped
}

var demoWorkers = [][]demoWorker{
	{ // Shop API
		{id: "5eed0000-0000-4000-8000-000000000001", host: "7c1f0a92be34", connection: "redis", queues: []string{"default", "notifications", "mail"}, timeout: 90 * time.Second, up: 38 * time.Minute, memoryMB: 58, perMinute: 3, job: `App\Jobs\GenerateInvoicePdf`},
		{id: "5eed0000-0000-4000-8000-000000000002", host: "e08b6d4451fa", connection: "redis", queues: []string{"default", "notifications", "mail"}, timeout: 90 * time.Second, up: 21 * time.Minute, memoryMB: 52, perMinute: 3, job: `App\Mail\OrderConfirmation`},
		{id: "5eed0000-0000-4000-8000-000000000003", host: "2ad95c7710ce", connection: "redis", queues: []string{"integrations"}, timeout: 90 * time.Second, up: 55 * time.Minute, memoryMB: 47, perMinute: 1, job: `App\Jobs\SyncInventoryItem`},
		{id: "5eed0000-0000-4000-8000-000000000004", host: "b3f7e2196d08", connection: "redis-long", queues: []string{"long"}, timeout: time.Hour, up: 44 * time.Minute, memoryMB: 171, job: `App\Jobs\RebuildProductCatalog`, jobFor: 24 * time.Minute},
	},
	{ // Billing Worker
		{id: "5eed0000-0000-4000-8000-000000000011", host: "91d3c05ae7b2", connection: "redis", queues: []string{"billing", "mail", "notifications"}, timeout: 60 * time.Second, up: 12 * time.Minute, memoryMB: 61, perMinute: 1, job: `App\Jobs\ChargeSubscription`},
		{id: "5eed0000-0000-4000-8000-000000000012", host: "4be8f1720c9d", connection: "database", queues: []string{"media"}, timeout: 10 * time.Minute, up: 3 * time.Hour, memoryMB: 139, job: `App\Jobs\ProcessPodcast`, jobFor: 70 * time.Second},
		{id: "5eed0000-0000-4000-8000-000000000013", host: "c60a2f84d517", connection: "redis", queues: []string{stoppedQueue}, timeout: 2 * time.Minute, up: 5 * time.Hour, memoryMB: 126, perMinute: 1, job: `App\Jobs\SyncInvoiceToXero`, stopped: true},
	},
	{ // Marketing Site
		{id: "5eed0000-0000-4000-8000-000000000021", host: "marketing-1", connection: "database", queues: []string{"default"}, timeout: 60 * time.Second, up: 9 * 24 * time.Hour, memoryMB: 44, job: `App\Jobs\SubscribeToNewsletter`},
	},
}

// workerSim makes up the workers' reports for any minute since it was started.
type workerSim struct {
	rng *rand.Rand
	now time.Time // when seeding started
}

func (s *workerSim) item(w demoWorker, at time.Time) ingest.QueueWorkerItem {
	started := s.now.Add(-w.up)
	i := ingest.QueueWorkerItem{
		ID: w.id, Timestamp: at.Format(time.RFC3339Nano), Host: w.host, PID: 1, Connection: w.connection, Queues: w.queues, State: store.WorkerIdle,
		Memory: (w.memoryMB + s.rng.Int64N(3)) << 20, Jobs: int64(at.Sub(started).Minutes()) * w.perMinute, StartedAt: started.Format(time.RFC3339Nano),
	}
	jobStarted := at.Add(-time.Duration(s.rng.IntN(4000)) * time.Millisecond)
	switch {
	case w.stopped:
		i.State, i.Reason = store.WorkerStopped, "memory_limit"
		return i
	case w.jobFor > 0 && at.Sub(s.now) < w.timeout-w.jobFor:
		jobStarted = s.now.Add(-w.jobFor)
	case s.rng.IntN(3) > 0:
		return i
	}
	timeout := int64(w.timeout.Seconds())
	i.State, i.Job, i.JobStartedAt, i.Timeout = store.WorkerBusy, w.job, jobStarted.Format(time.RFC3339Nano), &timeout
	return i
}

// send stores the reports of one project's workers, those that are running or
// the one that stopped.
func (s *workerSim) send(ctx context.Context, st *store.Store, project int, at time.Time, stopped bool) (int, error) {
	p := projects[project]
	b := &ingest.TelemetryBatch{BatchID: newUUID(), Environment: "production", Release: releases[len(releases)-1]}
	for _, w := range demoWorkers[project] {
		if w.stopped == stopped {
			b.QueueWorkers = append(b.QueueWorkers, s.item(w, at))
		}
	}
	if len(b.QueueWorkers) == 0 {
		return 0, nil
	}
	st.SetClock(func() time.Time { return at })
	valid, err := ingest.ValidateTelemetry(b, p.envs, at)
	if err != nil {
		return 0, fmt.Errorf("queue workers of %s: %w", p.name, err)
	}
	_, _, err = st.IngestTelemetry(ctx, p.id, valid)
	return len(b.QueueWorkers), err
}

// seedWorkers stores each worker's last report.
func seedWorkers(ctx context.Context, st *store.Store, rng *rand.Rand) (*workerSim, int, error) {
	defer st.SetClock(time.Now)
	s := &workerSim{rng: rng, now: time.Now().UTC()}
	total := 0
	for project := range projects {
		gone, err := s.send(ctx, st, project, s.now.Add(-queueStoppedFor), true)
		if err != nil {
			return nil, total, err
		}
		running, err := s.send(ctx, st, project, s.now, false)
		if err != nil {
			return nil, total, err
		}
		total += gone + running
	}
	return s, total, nil
}
