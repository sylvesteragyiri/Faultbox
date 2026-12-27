package main

import (
	"context"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// The demo schedule shows every state of the page: healthy, failed, skipped,
// missed and late tasks.
func TestSeededScheduleFillsThePage(t *testing.T) {
	ctx := context.Background()
	st := testutil.OpenStore(t)
	for _, p := range projects {
		p.id = 0 // another test's database had them
	}
	if _, err := ensureProjects(ctx, st); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: deterministic demo data, not security
	runs, err := seedSchedule(ctx, st, rng, 10, nil, false)
	if err != nil || runs < 2000 {
		t.Fatalf("%d runs, %v", runs, err)
	}
	sum, _, err := st.ScheduleOverview(ctx, store.TelemetryScope{}, 14)
	if err != nil || sum.Failed == 0 || sum.Skipped == 0 || sum.Runs()+sum.Skipped != int64(runs) {
		t.Errorf("summary = %+v, %v", sum, err)
	}
	tasks, late, err := st.ScheduleHealth(ctx, store.TelemetryScope{})
	if err != nil || tasks != 12 || late != 2 {
		t.Errorf("%d tasks, %d late, %v; want 12, with the Marketing Site's 2 late", tasks, late, err)
	}
	list, _, err := st.ScheduledTasks(ctx, store.TelemetryScope{ProjectID: projects[1].id}, 14, store.StatsQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	missed := 0
	for _, task := range list {
		if !task.MissedAt.IsZero() && task.MissedAt.Before(time.Now()) {
			missed++
		}
	}
	if missed != 2 { // billing:charge-due and the backup run at night
		t.Errorf("%d missed tasks: %+v", missed, list)
	}
}
