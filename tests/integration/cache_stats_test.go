package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func cacheCount(name, key string, c store.CacheTotals, at time.Time) store.NewCacheCount {
	return store.NewCacheCount{
		Environment: "production", Store: name, Key: key, At: at,
		Hits: c.Hits, Misses: c.Misses, Writes: c.Writes, Deletes: c.Deletes, Failures: c.Failures,
	}
}

func TestCacheOverviewAddsUpToItsCharts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	now := time.Date(2026, 12, 14, 15, 32, 0, 0, time.UTC)
	st.SetClock(func() time.Time { return now })
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	other, _ := testutil.NewProjectKey(t, st, "Other")

	staging := cacheCount("redis", "users:*", store.CacheTotals{Hits: 100}, now)
	staging.Environment = "staging"
	ingestBatch(t, st, shop.ID, store.TelemetryBatch{Cache: []store.NewCacheCount{
		cacheCount("redis", "users:*", store.CacheTotals{Hits: 3, Misses: 1, Writes: 1, Deletes: 2, Failures: 1}, now),
		cacheCount("file", "reports:*", store.CacheTotals{Hits: 4}, now.AddDate(0, 0, -6)),
		cacheCount("file", "reports:*", store.CacheTotals{Hits: 50}, now.AddDate(0, 0, -7)), // outside a week
		cacheCount("redis", "users:*", store.CacheTotals{Misses: 5}, now.AddDate(0, 0, 1)),  // an app whose clock is ahead
		staging,
	}})
	ingestBatch(t, st, other.ID, store.TelemetryBatch{Cache: []store.NewCacheCount{cacheCount("redis", "users:*", store.CacheTotals{Hits: 1000}, now)}})

	total, trend, err := st.CacheOverview(ctx, store.TelemetryScope{ProjectID: shop.ID, Environment: "production"}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if want := (store.CacheTotals{Hits: 7, Misses: 6, Writes: 1, Deletes: 2, Failures: 1}); total != want {
		t.Errorf("totals = %+v, want %+v", total, want)
	}
	if len(trend) != 7 || trend[0].Hits != 4 || trend[0].Day.Format(time.DateOnly) != "2026-12-08" {
		t.Errorf("trend = %+v", trend)
	}
	if today := trend[len(trend)-1]; today.Hits != 3 || today.Misses != 6 || today.Failures != 1 {
		t.Errorf("today = %+v", today)
	}
	if empty, trend, err := st.CacheOverview(ctx, store.TelemetryScope{ProjectID: shop.ID, Environment: "local"}, 7); err != nil || empty.Operations() != 0 || len(trend) != 7 {
		t.Errorf("nothing counted: %+v, %d days, %v", empty, len(trend), err)
	}
}

func TestCacheStatsOrderAndSearch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	now := time.Now().UTC()
	ingestBatch(t, st, shop.ID, store.TelemetryBatch{Cache: []store.NewCacheCount{
		cacheCount("redis", "busy", store.CacheTotals{Hits: 900, Misses: 100, Writes: 100}, now.Add(-3*time.Minute)),          // 90%
		cacheCount("redis", "Cold", store.CacheTotals{Hits: 10, Misses: 190, Writes: 190}, now.Add(-2*time.Minute)),           // 5%
		cacheCount("file", "broken", store.CacheTotals{Hits: 20, Misses: 20, Writes: 3, Failures: 17}, now.Add(-time.Minute)), // 50%
		cacheCount("file", "locks", store.CacheTotals{Writes: 5, Deletes: 5}, now),                                            // never read
	}})
	for _, tt := range []struct {
		sort   store.StatsSort
		asc    bool
		search string
		want   string
	}{
		{store.SortFailing, false, "", "broken busy Cold locks"}, // then the busiest
		{"unknown", false, "", "broken busy Cold locks"},
		{store.SortKey, true, "", "broken busy Cold locks"},
		{store.SortKey, false, "", "locks Cold busy broken"},
		{store.SortHitRate, true, "", "Cold broken busy locks"},
		{store.SortHitRate, false, "", "busy broken Cold locks"}, // never read: last either way
		{store.SortHits, false, "", "busy broken Cold locks"},
		{store.SortMisses, false, "", "Cold busy broken locks"},
		{store.SortWrites, false, "", "Cold busy locks broken"},
		{store.SortDeletes, false, "", "locks busy Cold broken"},
		{store.SortLastRun, false, "", "locks broken Cold busy"},
		{store.SortFailing, false, "FILE", "broken locks"}, // the store's name
		{store.SortFailing, false, "cold", "Cold"},
		{store.SortFailing, false, "%", ""}, // literally
	} {
		stats, total, err := st.CacheStats(ctx, store.TelemetryScope{ProjectID: shop.ID}, 7, "", store.StatsQuery{Search: tt.search, Sort: tt.sort, Asc: tt.asc, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, c := range stats {
			got = append(got, c.Key)
		}
		if strings.Join(got, " ") != tt.want || total != len(got) {
			t.Errorf("sort %s (asc %v), search %q = %v of %d, want %s", tt.sort, tt.asc, tt.search, got, total, tt.want)
		}
	}
	if stats, total, err := st.CacheStats(ctx, store.TelemetryScope{}, 7, "", store.StatsQuery{Limit: 1}); err != nil || len(stats) != 1 || total != 4 {
		t.Errorf("one of four = %d of %d, %v", len(stats), total, err)
	}
	if stats, total, err := st.CacheStats(ctx, store.TelemetryScope{}, 7, "file", store.StatsQuery{Search: "lock", Limit: 10}); err != nil || total != 1 || stats[0].Key != "locks" {
		t.Errorf("one store, searched = %+v, %v", stats, err)
	}
	stores, err := st.CacheStores(ctx, store.TelemetryScope{}, 7)
	if err != nil || len(stores) != 2 || stores[0].Store != "redis" || stores[0].Keys != 2 || stores[0].Hits != 910 || stores[1].Failures != 17 {
		t.Errorf("stores = %+v, %v", stores, err)
	}
}
