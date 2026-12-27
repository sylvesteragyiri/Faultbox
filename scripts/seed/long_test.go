package main

import (
	"context"
	"math/rand/v2"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// The back office gives every table per name a second page: 50 rows each, and
// 100 of cache patterns.
func TestSeededLongTablesHavePages(t *testing.T) { // not parallel: it changes the shared projects
	ctx := context.Background()
	st := testutil.OpenStore(t)
	for _, p := range projects {
		p.id = 0 // another test's database had them
	}
	if _, err := ensureProjects(ctx, st); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: deterministic demo data, not security
	if _, _, err := seedTelemetry(ctx, st, rng, 3, 2, onlyLong, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := seedSchedule(ctx, st, rng, 3, adminSchedule(), true); err != nil {
		t.Fatal(err)
	}
	const days = 7
	var (
		sc     store.TelemetryScope
		window = store.RequestWindow{Days: days}
		one    = store.StatsQuery{Limit: 1}
		totals = map[string]int{}
		errs   = map[string]error{}
	)
	_, totals["routes"], errs["routes"] = st.RequestRoutes(ctx, sc, window, one)
	_, totals["queries"], errs["queries"] = st.QueryShapes(ctx, sc, window, store.QueryList{StatsQuery: one})
	_, totals["sources"], errs["sources"] = st.QuerySources(ctx, sc, window, store.QueryList{StatsQuery: one})
	_, totals["hosts"], errs["hosts"] = st.OutgoingHosts(ctx, sc, store.OutgoingWindow{Days: days}, one)
	_, totals["jobs"], errs["jobs"] = st.JobRunStats(ctx, sc, days, one)
	_, totals["commands"], errs["commands"] = st.CommandStats(ctx, sc, days, one)
	_, totals["tasks"], errs["tasks"] = st.ScheduledTasks(ctx, sc, days, one)
	_, totals["notifications"], errs["notifications"] = st.DeliveryStats(ctx, store.NotificationDeliveries, sc, days, one)
	_, totals["mail"], errs["mail"] = st.DeliveryStats(ctx, store.MailDeliveries, sc, days, one)
	_, totals["cache"], errs["cache"] = st.CacheStats(ctx, sc, days, "", one)
	for name, total := range totals {
		page := 50
		if name == "cache" {
			page = 100
		}
		if errs[name] != nil || total <= page {
			t.Errorf("%s: %d rows, %v; want more than %d", name, total, errs[name], page)
		}
	}
}
