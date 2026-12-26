package main

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// The seeded reports must pass the API's validation and show every state of
// the Jobs page's queues: fine, falling behind, caught up and silent.
func TestSeededQueueSizesShowEveryState(t *testing.T) {
	st := testutil.OpenStore(t)
	for _, p := range projects {
		p.id = 0 // another test's database had them
	}
	if _, err := ensureProjects(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: deterministic demo data, not security
	sim, reports, err := seedQueueSizes(t.Context(), st, rng, 1)
	if err != nil || reports == 0 {
		t.Fatalf("%d reports, %v", reports, err)
	}
	next := sim.now.Add(time.Minute)
	if _, err := sim.send(t.Context(), st, stoppedProject, next, next); err != nil {
		t.Fatalf("the next live report: %v", err)
	}
	st.SetClock(time.Now)

	list, totals, err := st.QueueSizes(t.Context(), store.TelemetryScope{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	silent := totals.Queues - totals.Fresh
	if want := len(demoQueues(silentProject)); silent != want || totals.Fresh == 0 {
		t.Errorf("%d queues without a recent report, want %d; %d with one", silent, want, totals.Fresh)
	}
	if q := list[0]; q.Queue != stoppedQueue || q.Pending < 60 || *q.OldestWaitMs != (queueStoppedFor+time.Minute).Milliseconds() {
		t.Errorf("the first queue should be the one without workers: %+v", q)
	}
	for _, q := range list {
		if q.ProjectID != projects[behindProject].id || q.Queue != behindQueue {
			continue
		}
		var peak int64
		for _, n := range q.Trend {
			peak = max(peak, n)
		}
		if peak < 80 || q.Pending > 20 {
			t.Errorf("%s should have caught up: peak %d, now %d", q.Queue, peak, q.Pending)
		}
	}
}
