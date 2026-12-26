package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Queue size demo data: every queue the seeded jobs run on, once a minute.
// They are nearly empty, as queues with enough workers are, except that
//
//   - the workers of the Billing Worker's integrations queue stopped a while
//     ago, so its jobs pile up;
//   - the Shop API's mail queue fell behind and caught up in the last hour;
//   - the Marketing Site's scheduler stopped, so its last report is old.
//
// Reports go through the real validation and ingest code. Only the last two
// days are seeded: Faultbox keeps no more by default.

const (
	queueSizeDays    = 2
	queueStoppedFor  = 42 * time.Minute // integrations has no worker
	queueSilentFor   = 3 * time.Hour    // Marketing Site doesn't report
	queueBehindFrom  = 50 * time.Minute // mail falls behind...
	queueCaughtUp    = 15 * time.Minute // ...until this long ago
	stoppedProject   = 1
	stoppedQueue     = "integrations"
	behindProject    = 0
	behindQueue      = "mail"
	silentProject    = 2
	stoppedPerMinute = 1.6
	behindPerMinute  = 7
)

// demoQueue is one queue of a project, and how busy it is.
type demoQueue struct {
	connection, queue string
	perHour           float64
}

// queueSim makes up queue sizes for any minute since it was started.
type queueSim struct {
	rng *rand.Rand
	now time.Time // when seeding started
}

// demoQueues lists a project's queues, by its seeded jobs.
func demoQueues(project int) []demoQueue {
	var out []demoQueue
	index := map[[2]string]int{}
	for _, j := range telemetryFor[project].jobs {
		key := [2]string{j.connection, j.queue}
		if _, ok := index[key]; !ok {
			index[key] = len(out)
			out = append(out, demoQueue{connection: j.connection, queue: j.queue})
		}
		out[index[key]].perHour += j.perHour
	}
	return out
}

func (s *queueSim) item(project int, q demoQueue, at time.Time) ingest.QueueSizeItem {
	load := diurnal(at)
	pending := int64(poisson(s.rng, load*q.perHour/40))
	wait := time.Duration(200+s.rng.IntN(4000)) * time.Millisecond
	delayed := int64(poisson(s.rng, load*q.perHour/30)) // retries waiting for their next attempt
	reserved := int64(s.rng.IntN(3))
	ago := s.now.Sub(at)
	switch {
	case project == stoppedProject && q.queue == stoppedQueue && ago < queueStoppedFor:
		wait = queueStoppedFor - ago
		pending, reserved = 1+int64(wait.Minutes()*stoppedPerMinute), 0
	case project == behindProject && q.queue == behindQueue && ago < queueBehindFrom && ago > queueCaughtUp:
		middle := (queueBehindFrom + queueCaughtUp) / 2
		wait = min(queueBehindFrom-ago, ago-queueCaughtUp) / 2
		pending = 5 + int64((queueBehindFrom-middle-(ago-middle).Abs()).Minutes()*behindPerMinute)
	}
	i := ingest.QueueSizeItem{Timestamp: at.Format(time.RFC3339Nano), Connection: q.connection, Queue: q.queue, Pending: &pending, Delayed: &delayed, Reserved: &reserved}
	if pending > 0 {
		ms := wait.Milliseconds()
		i.OldestWaitMs = &ms
	}
	return i
}

// send stores one project's reports for the minutes from first to last.
func (s *queueSim) send(ctx context.Context, st *store.Store, project int, first, last time.Time) (int, error) {
	p := projects[project]
	b := &ingest.TelemetryBatch{BatchID: newUUID(), Environment: "production", Release: releases[len(releases)-1]}
	for at := first; !at.After(last); at = at.Add(time.Minute) {
		for _, q := range demoQueues(project) {
			b.QueueSizes = append(b.QueueSizes, s.item(project, q, at))
		}
	}
	st.SetClock(func() time.Time { return last })
	valid, err := ingest.ValidateTelemetry(b, p.envs, last)
	if err != nil {
		return 0, fmt.Errorf("queue sizes of %s at %s: %w", p.name, last.Format(time.RFC3339), err)
	}
	_, _, err = st.IngestTelemetry(ctx, p.id, valid)
	return len(b.QueueSizes), err
}

// seedQueueSizes stores the reports of the last days, in batches of an hour,
// ending in one about this moment.
func seedQueueSizes(ctx context.Context, st *store.Store, rng *rand.Rand, days int) (*queueSim, int, error) {
	defer st.SetClock(time.Now)
	s := &queueSim{rng: rng, now: time.Now().UTC()}
	total := 0
	for project := range projects {
		end := s.now
		if project == silentProject {
			end = end.Add(-queueSilentFor)
		}
		hours := min(days, queueSizeDays) * 24
		for h := hours; h > 0; h-- {
			last := end.Add(-time.Duration(h-1) * time.Hour)
			n, err := s.send(ctx, st, project, last.Add(-59*time.Minute), last)
			if err != nil {
				return nil, total, err
			}
			total += n
		}
	}
	return s, total, nil
}

// live reports once a minute, as faultbox:flush does, until the program is
// stopped. Without it, the pages say after 3 minutes that reports have
// stopped.
func live(ctx context.Context, st *store.Store, octane *octaneSim, queues *queueSim, workers *workerSim) error {
	defer st.SetClock(time.Now)
	fmt.Fprintln(os.Stderr, "Reporting every minute. Press Ctrl+C to stop.")
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			now := time.Now().UTC()
			if octane != nil {
				if err := octane.send(ctx, st, now); err != nil {
					return err
				}
			}
			for project := range projects {
				if workers != nil {
					if _, err := workers.send(ctx, st, project, now, false); err != nil {
						return err
					}
				}
				if queues == nil || project == silentProject {
					continue
				}
				if _, err := queues.send(ctx, st, project, now, now); err != nil {
					return err
				}
			}
		}
	}
}
