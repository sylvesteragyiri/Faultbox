package main

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// The seeded workers must pass the API's validation and fit the seeded
// queues: every one has a worker, except the queue whose jobs pile up.
func TestSeededWorkersCoverTheQueues(t *testing.T) {
	st := testutil.OpenStore(t)
	for _, p := range projects {
		p.id = 0 // another test's database had them
	}
	if _, err := ensureProjects(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	var sim *workerSim
	for range 2 { // seeding again updates the same workers
		var err error
		if sim, _, err = seedWorkers(t.Context(), st, rand.New(rand.NewPCG(1, 2))); err != nil { //nolint:gosec // G404: deterministic demo data, not security
			t.Fatal(err)
		}
	}
	check := func() {
		t.Helper()
		workers, totals, err := st.QueueWorkers(t.Context(), store.TelemetryScope{}, 100)
		if err != nil || totals.Running != 7 || totals.Busy < 2 || totals.Ended != 1 {
			t.Fatalf("%+v, %v", totals, err)
		}
		if w := workers[len(workers)-1]; w.Running() || w.Reason != "memory_limit" {
			t.Errorf("the last one should have run out of memory: %+v", w)
		}
		queues, err := st.WorkerQueues(t.Context(), store.TelemetryScope{})
		if err != nil {
			t.Fatal(err)
		}
		for project, p := range projects {
			for _, d := range demoQueues(project) {
				i := slices.IndexFunc(queues, func(q store.WorkerQueue) bool {
					return q.ProjectID == p.id && q.Connection == d.connection && q.Queue == d.queue
				})
				if i < 0 {
					t.Errorf("%s: no worker ever listened to %s", p.name, d.queue)
				} else if stopped := project == stoppedProject && d.queue == stoppedQueue; queues[i].Unattended() != stopped {
					t.Errorf("%s: %+v", p.name, queues[i])
				}
			}
		}
	}
	check()
	next := sim.now.Add(time.Minute)
	for project := range projects {
		if _, err := sim.send(t.Context(), st, project, next, false); err != nil {
			t.Fatalf("the next live report: %v", err)
		}
	}
	check()
}
