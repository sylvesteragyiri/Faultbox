package integration

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// queryTotal is n queries of us each.
func queryTotal(n, us int64) store.QueryCounts {
	c := store.QueryCounts{Queries: n, TotalUs: n * us, MaxUs: us}
	i := 0
	for i < len(store.QueryBucketBounds) && us > store.QueryBucketBounds[i] {
		i++
	}
	c.D[i] = n
	return c
}

func shapeCount(sql string, n, us int64, at time.Time) store.NewQueryCount {
	return store.NewQueryCount{Environment: "production", Connection: "mysql", SQL: sql, At: at, QueryCounts: queryTotal(n, us)}
}

func sourceCount(kind, name string, runs, queries int64, at time.Time) store.NewQuerySource {
	return store.NewQuerySource{
		QuerySource: store.QuerySource{Kind: kind, Name: name}, Environment: "production", At: at,
		QuerySourceCounts: store.QuerySourceCounts{Runs: runs, Queries: queries, TotalUs: queries * 1000, MaxQueries: queries/runs + 1},
	}
}

func exampleQuery(sql, kind string, at time.Time) store.NewQuerySample {
	s := store.NewQuerySample{Environment: "production", Connection: "mysql", SQL: sql, Kind: kind, DurationUs: 250_000, Times: 1, At: at}
	if kind == store.QueryRepeated {
		s.Times = 30
	}
	return s
}

func TestQueriesAreTotalled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, db := openStoreWithDB(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	billing, _ := testutil.NewProjectKey(t, st, "Billing")
	noon := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour) // yesterday

	repeated := shapeCount("select a", 40, 300, noon)
	repeated.Repeated, repeated.MaxRepeats = 2, 25
	reader := shapeCount("select a", 1, 700, noon)
	reader.Connection = "mysql::read"
	sample := exampleQuery("select a", store.QueryRepeated, noon)
	sample.Origin = "app/A.php:1"
	batch := store.TelemetryBatch{
		BatchID: testutil.NewEventID(),
		Queries: []store.NewQueryCount{
			shapeCount("select a", 4, 700, noon), repeated, reader, shapeCount("select b", 1, 150_000, noon),
			shapeCount("select a", 1, 700, noon.Add(12*time.Hour)), // midnight: the next day
		},
		QueryMinutes: []store.NewQueryMinute{
			{Environment: "production", Connection: "mysql", At: noon.Add(59 * time.Second), QueryCounts: queryTotal(4, 700)},
			{Environment: "production", Connection: "mysql", At: noon.Add(60 * time.Second), QueryCounts: queryTotal(1, 700)},
		},
		QuerySources: []store.NewQuerySource{
			sourceCount("request", "GET /a", 2, 20, noon), sourceCount("request", "GET /a", 1, 30, noon), sourceCount("job", "GET /a", 1, 1, noon),
		},
		QuerySamples: []store.NewQuerySample{sample},
	}
	for i := range 2 { // the SDK's retry counts once
		if dup, _, err := st.IngestTelemetry(ctx, shop.ID, batch); err != nil || dup != (i == 1) {
			t.Fatalf("ingest %d: duplicate %v, %v", i, dup, err)
		}
	}
	moved := exampleQuery("select a", store.QuerySlow, noon)
	moved.Origin = "app/B.php:2"
	ingestCalls(t, st, shop.ID, store.TelemetryBatch{
		Queries:      []store.NewQueryCount{shapeCount("select a", 1, 900, noon.Add(time.Hour))},
		QuerySamples: []store.NewQuerySample{moved, exampleQuery("select a", store.QuerySlow, noon)}, // no origin keeps the last one
	})
	ingestCalls(t, st, billing.ID, store.TelemetryBatch{Queries: []store.NewQueryCount{shapeCount("select a", 7, 700, noon)}})

	day := noon.Unix() / 86400
	want := []string{
		fmt.Sprintf("%d|select a|mysql|45|15700|900|2|25|40|5|0", day),
		fmt.Sprintf("%d|select a|mysql::read|1|700|700|0|0|0|1|0", day),
		fmt.Sprintf("%d|select b|mysql|1|150000|150000|0|0|0|0|1", day),
		fmt.Sprintf("%d|select a|mysql|1|700|700|0|0|0|1|0", day+1),
	}
	if got := rows(t, db, `SELECT day, sql, connection, queries, total_us, max_us, repeated, max_repeats, d0, d1, d8
		FROM app_query_daily_counts JOIN app_query_shapes s ON s.id = shape_id WHERE s.project_id = ? ORDER BY day, sql, connection`, shop.ID); !slices.Equal(got, want) {
		t.Errorf("per shape:\n%v\nwant\n%v", got, want)
	}
	want = []string{fmt.Sprintf("%d|mysql|46|165700|150000", day), fmt.Sprintf("%d|mysql::read|1|700|700", day), fmt.Sprintf("%d|mysql|1|700|700", day+1)}
	if got := rows(t, db, `SELECT day, connection, queries, total_us, max_us FROM app_query_daily_totals WHERE project_id = ? ORDER BY day, connection`, shop.ID); !slices.Equal(got, want) {
		t.Errorf("per day:\n%v\nwant\n%v", got, want)
	}
	want = []string{fmt.Sprintf("%d|4", noon.UnixMilli()), fmt.Sprintf("%d|1", noon.Add(time.Minute).UnixMilli())}
	if got := rows(t, db, `SELECT minute, queries FROM app_query_minute_totals ORDER BY minute`); !slices.Equal(got, want) {
		t.Errorf("per minute: %v, want %v", got, want)
	}
	want = []string{"job|GET /a|1|1|1000|2", "request|GET /a|3|50|50000|31"}
	if got := rows(t, db, `SELECT kind, name, runs, queries, total_us, max_queries FROM app_query_source_daily_counts ORDER BY kind`); !slices.Equal(got, want) {
		t.Errorf("per source: %v, want %v", got, want)
	}
	// One text per project, seen on its latest day.
	want = []string{fmt.Sprintf("select a|app/B.php:2|%d", (day+1)*86_400_000), fmt.Sprintf("select b||%d", day*86_400_000)}
	if got := rows(t, db, `SELECT sql, COALESCE(origin, ''), seen_at FROM app_query_shapes WHERE project_id = ? ORDER BY sql`, shop.ID); !slices.Equal(got, want) {
		t.Errorf("shapes: %v, want %v", got, want)
	}
	if envs, err := st.KnownEnvironments(ctx, shop.ID); err != nil || !slices.Contains(envs, "production") {
		t.Errorf("environments = %v, %v", envs, err)
	}
}

func TestQueryCaps(t *testing.T) {
	t.Parallel()
	st, db := openStoreWithDB(t)
	p, _ := testutil.NewProjectKey(t, st, "Shop")
	noon := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)

	for from := 0; from < store.QueryShapeCap+100; from += 500 {
		var b store.TelemetryBatch
		for i := from; i < min(from+500, store.QueryShapeCap+100); i++ {
			b.Queries = append(b.Queries, shapeCount(fmt.Sprintf("select c%d", i), 1, 5, noon))
			b.QuerySources = append(b.QuerySources, sourceCount("request", fmt.Sprintf("GET /r%d", i), 1, 1, noon))
		}
		ingestCalls(t, st, p.ID, b)
	}
	var b store.TelemetryBatch
	for i := range store.QueryConnectionCap + 5 {
		c := shapeCount("select c1", 1, 5, noon) // a known shape still counts as itself
		c.Connection = fmt.Sprintf("tenant%d", i)
		b.Queries = append(b.Queries, c)
	}
	b.QuerySamples = []store.NewQuerySample{exampleQuery("select brand_new", store.QuerySlow, noon)}
	ingestCalls(t, st, p.ID, b)

	if got := rows(t, db, `SELECT COUNT(*) FROM app_query_shapes`); got[0] != fmt.Sprint(store.QueryShapeCap+1) {
		t.Errorf("%s shapes stored", got[0])
	}
	if got := rows(t, db, `SELECT sql, SUM(queries) FROM app_query_daily_counts JOIN app_query_shapes ON id = shape_id WHERE sql IN ('(other)', 'select c1') GROUP BY sql ORDER BY sql`); !slices.Equal(got, []string{"(other)|100", "select c1|26"}) {
		t.Errorf("past the cap: %v", got)
	}
	if got := rows(t, db, `SELECT name, kind, runs FROM app_query_source_daily_counts WHERE name = '(other)'`); !slices.Equal(got, []string{"(other)||100"}) {
		t.Errorf("sources past the cap: %v", got)
	}
	if got := rows(t, db, `SELECT COUNT(*), SUM(queries) FILTER (WHERE connection = '(other)') FROM app_query_daily_totals`); !slices.Equal(got, []string{fmt.Sprintf("%d|6", store.QueryConnectionCap+1)}) {
		t.Errorf("connections past the cap: %v", got)
	}
	if got := rows(t, db, `SELECT sql FROM app_query_samples JOIN app_query_shapes s ON s.id = shape_id`); !slices.Equal(got, []string{store.QueryOther}) {
		t.Errorf("an example of a shape past the cap is stored under %v", got)
	}

	// Examples: of each kind per shape, in one batch or over several.
	for range 3 {
		var b store.TelemetryBatch
		for range 4 {
			b.QuerySamples = append(b.QuerySamples, exampleQuery("select c7", store.QuerySlow, noon), exampleQuery("select c7", store.QueryRepeated, noon))
		}
		ingestCalls(t, st, p.ID, b)
	}
	perKind := `SELECT kind, COUNT(*) FROM app_query_samples JOIN app_query_shapes s ON s.id = shape_id WHERE sql = 'select c7' GROUP BY kind ORDER BY kind`
	if got := rows(t, db, perKind); !slices.Equal(got, []string{"repeated|5", "slow|5"}) {
		t.Errorf("examples of one shape = %v", got)
	}
	// And per project.
	b = store.TelemetryBatch{}
	for i := range 300 {
		for range 3 {
			b.QuerySamples = append(b.QuerySamples, exampleQuery(fmt.Sprintf("select c%d", i), store.QuerySlow, noon))
		}
	}
	ingestCalls(t, st, p.ID, b)
	if got := rows(t, db, `SELECT COUNT(*) FROM app_query_samples WHERE kind = 'slow'`); got[0] != fmt.Sprint(store.QueryProjectSampleCap) {
		t.Errorf("%s slow examples in a day", got[0])
	}
	// The next day has places of its own, for examples and shapes.
	ingestCalls(t, st, p.ID, store.TelemetryBatch{QuerySamples: []store.NewQuerySample{
		exampleQuery("select c7", store.QuerySlow, noon.Add(13*time.Hour)), exampleQuery("select fresh", store.QuerySlow, noon.Add(13*time.Hour)),
	}})
	if got := rows(t, db, perKind); got[1] != "slow|6" {
		t.Errorf("after midnight: %v", got)
	}
	if got := rows(t, db, `SELECT COUNT(*) FROM app_query_shapes WHERE sql = 'select fresh'`); got[0] != "1" {
		t.Error("a new day should take new shapes")
	}
}

func TestQueryStats(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	billing, _ := testutil.NewProjectKey(t, st, "Billing")
	now := time.Date(2026, 12, 14, 10, 17, 20, 0, time.UTC)
	st.SetClock(func() time.Time { return now })

	loop := shapeCount("select loop", 300, 1000, now)
	loop.Repeated, loop.MaxRepeats, loop.Connection = 3, 90, "tenant"
	staging := shapeCount("select 100%_off", 1, 900_000, now)
	staging.Environment = "staging"
	origin := exampleQuery("select loop", store.QueryRepeated, now)
	origin.Origin = "app/Http/OrderController.php:12"
	ingestCalls(t, st, shop.ID, store.TelemetryBatch{
		Queries: []store.NewQueryCount{
			shapeCount("select orders", 50, 20_000, now), loop, staging,
			shapeCount("select orders", 10, 20_000, now.AddDate(0, 0, -1)),
			shapeCount("select orders", 10, 20_000, now.AddDate(0, 0, -7)), // outside 7 days
		},
		QueryMinutes: []store.NewQueryMinute{
			{Environment: "production", Connection: "mysql", At: now, QueryCounts: queryTotal(3, 50)},
			{Environment: "production", Connection: "tenant", At: now.Add(3 * time.Minute), QueryCounts: queryTotal(1, 5000)}, // a clock ahead
			{Environment: "production", Connection: "mysql", At: now.Add(-59 * time.Minute), QueryCounts: queryTotal(2, 50)},
			{Environment: "production", Connection: "mysql", At: now.Add(-61 * time.Minute), QueryCounts: queryTotal(4, 50)},
		},
		QuerySources: []store.NewQuerySource{
			sourceCount("request", "GET /orders", 100, 500, now), sourceCount("job", `App\Jobs\Sync`, 2, 60, now), sourceCount("command", "app:sync", 1, 1000, now.AddDate(0, 0, -8)),
		},
		QuerySamples: []store.NewQuerySample{origin},
	})
	ingestCalls(t, st, billing.ID, store.TelemetryBatch{Queries: []store.NewQueryCount{shapeCount("select orders", 100, 20_000, now)}})

	week, hour, day := store.RequestWindow{Days: 7}, store.RequestWindow{Recent: time.Hour}, store.RequestWindow{Recent: 24 * time.Hour}
	sc := store.TelemetryScope{ProjectID: shop.ID}
	sum, trend, conns, err := st.QueryOverview(ctx, sc, week, 0, "")
	if err != nil || sum.Queries != 361 || sum.Over100ms() != 1 || len(trend) != 7 || trend[6].Queries != 351 || trend[5].Queries != 10 {
		t.Errorf("week = %+v, %d steps, %v", sum, len(trend), err)
	}
	if len(conns) != 2 || conns[0].Name != "mysql" || conns[0].TotalUs != 2_100_000 || conns[1].Queries != 300 {
		t.Errorf("connections = %+v", conns)
	}
	sum, trend, conns, err = st.QueryOverview(ctx, sc, hour, 0, "")
	if err != nil || sum.Queries != 6 || len(trend) != 60 || trend[59].Queries != 4 || trend[0].Queries != 2 || len(conns) != 2 || conns[0].Name != "tenant" {
		t.Errorf("hour = %+v, %d steps, %+v, %v", sum, len(trend), conns, err)
	}
	if sum, _, _, err = st.QueryOverview(ctx, sc, day, 0, ""); err != nil || sum.Queries != 10 {
		t.Errorf("day = %+v, %v", sum, err)
	}

	// A connection limits the totals, not the list to choose another from.
	for name, want := range map[string]int64{"tenant": 300, "mysql": 61, "unknown": 0} {
		sum, trend, conns, err := st.QueryOverview(ctx, sc, week, 0, name)
		if err != nil || sum.Queries != want || trend[6].Queries > want || len(conns) != 2 {
			t.Errorf("%s = %+v, %+v, %v", name, sum, conns, err)
		}
	}
	if sum, _, conns, err := st.QueryOverview(ctx, sc, hour, 0, "tenant"); err != nil || sum.Queries != 1 || len(conns) != 2 {
		t.Errorf("tenant, last hour = %+v, %+v, %v", sum, conns, err)
	}

	list := func(sc store.TelemetryScope, w store.RequestWindow, q store.QueryList) ([]store.QueryShapeStat, string) {
		t.Helper()
		if q.Limit == 0 {
			q.Limit = 50
		}
		shapes, total, err := st.QueryShapes(ctx, sc, w, q)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{fmt.Sprint(total)}
		for _, s := range shapes {
			out = append(out, strings.TrimPrefix(s.SQL, "select "))
		}
		return shapes, strings.Join(out, " ")
	}
	for _, tc := range []struct {
		q    store.QueryList
		want string
	}{
		{store.QueryList{}, "3 orders 100%_off loop"},
		{store.QueryList{StatsQuery: store.StatsQuery{Sort: "nonsense"}}, "3 orders 100%_off loop"},
		{store.QueryList{StatsQuery: store.StatsQuery{Asc: true}}, "3 loop 100%_off orders"},
		{store.QueryList{StatsQuery: store.StatsQuery{Sort: store.SortCalls}}, "3 loop orders 100%_off"},
		{store.QueryList{StatsQuery: store.StatsQuery{Sort: store.SortAverage}}, "3 100%_off orders loop"},
		{store.QueryList{StatsQuery: store.StatsQuery{Sort: store.SortP95}}, "3 100%_off orders loop"},
		{store.QueryList{StatsQuery: store.StatsQuery{Sort: store.SortQuery, Asc: true}}, "3 100%_off loop orders"},
		{store.QueryList{StatsQuery: store.StatsQuery{Sort: store.SortConnection}}, "3 loop orders 100%_off"},
		{store.QueryList{Repeated: true}, "1 loop"},
		{store.QueryList{Connection: "tenant"}, "1 loop"},
		{store.QueryList{Connection: "mysql"}, "2 orders 100%_off"},
		{store.QueryList{Connection: "mysql", Repeated: true}, "0"},
		{store.QueryList{Connection: "unknown"}, "0"},
		{store.QueryList{StatsQuery: store.StatsQuery{Search: "ORDERS"}}, "1 orders"},
		{store.QueryList{StatsQuery: store.StatsQuery{Search: "ordercontroller"}}, "1 loop"}, // by where it came from
		{store.QueryList{StatsQuery: store.StatsQuery{Search: "%_"}}, "1 100%_off"},
		{store.QueryList{StatsQuery: store.StatsQuery{Search: "nope"}}, "0"},
		{store.QueryList{StatsQuery: store.StatsQuery{Limit: 1}}, "3 orders"},
	} {
		if _, got := list(sc, week, tc.q); got != tc.want {
			t.Errorf("%+v: %s, want %s", tc.q, got, tc.want)
		}
	}
	if _, got := list(store.TelemetryScope{ProjectID: shop.ID, Environment: "staging"}, hour, store.QueryList{}); got != "1 100%_off" {
		t.Errorf("staging: %s", got)
	}
	if _, got := list(store.TelemetryScope{}, week, store.QueryList{StatsQuery: store.StatsQuery{Search: "orders"}}); got != "2 orders orders" {
		t.Errorf("a shape belongs to one project: %s", got)
	}

	// One shape.
	shapes, _ := list(sc, week, store.QueryList{StatsQuery: store.StatsQuery{Search: "loop"}})
	s := shapes[0]
	if s.Queries != 300 || s.Repeated != 3 || s.MaxRepeats != 90 || s.Connections != "tenant" || s.Origin != "app/Http/OrderController.php:12" || s.ProjectID != shop.ID {
		t.Errorf("shape = %+v", s)
	}
	if sum, _, conns, err := st.QueryOverview(ctx, sc, week, s.ID, ""); err != nil || sum.Queries != 300 || len(conns) != 1 {
		t.Errorf("one shape = %+v, %+v, %v", sum, conns, err)
	}
	if runs, most, err := st.QueryRepeats(ctx, sc, week, s.ID); err != nil || runs != 3 || most != 90 {
		t.Errorf("repeats = %d, %d, %v", runs, most, err)
	}
	if got, err := st.QueryShape(ctx, s.ID); err != nil || got != s.QueryShape {
		t.Errorf("shape by ID = %+v, %v", got, err)
	}
	if _, err := st.QueryShape(ctx, 9999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown shape: %v", err)
	}

	for _, tc := range []struct {
		q    store.QueryList
		want string
	}{
		{store.QueryList{}, `2 App\Jobs\Sync GET /orders`},
		{store.QueryList{StatsQuery: store.StatsQuery{Asc: true}}, `2 GET /orders App\Jobs\Sync`},
		{store.QueryList{StatsQuery: store.StatsQuery{Sort: store.SortTotal}}, `2 GET /orders App\Jobs\Sync`},
		{store.QueryList{StatsQuery: store.StatsQuery{Sort: store.SortRuns}}, `2 GET /orders App\Jobs\Sync`},
		{store.QueryList{StatsQuery: store.StatsQuery{Sort: store.SortSource}}, `2 GET /orders App\Jobs\Sync`},
		{store.QueryList{StatsQuery: store.StatsQuery{Sort: store.SortMost, Asc: true}}, ``},
		{store.QueryList{StatsQuery: store.StatsQuery{Sort: store.SortTimePerRun, Asc: true}}, ``},
		{store.QueryList{StatsQuery: store.StatsQuery{Search: "jobs"}}, `1 App\Jobs\Sync`},
	} {
		tc.q.Limit = 50
		sources, total, err := st.QuerySources(ctx, sc, week, tc.q)
		if err != nil {
			t.Fatal(err)
		}
		got := fmt.Sprint(total)
		for _, s := range sources {
			got += " " + s.Name
		}
		if tc.want == "" { // ties in this data; that the order is valid SQL is enough
			tc.want = got
		}
		if got != tc.want {
			t.Errorf("sources %+v: %s, want %s", tc.q, got, tc.want)
		}
	}
}

func TestQuerySamplesAreListed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	p, _ := testutil.NewProjectKey(t, st, "Shop")
	now := time.Now().UTC()
	e := newEvent(p.ID, "f1", now)
	e.CorrelationID = "req-42"
	res, err := st.IngestBatch(ctx, []store.NewEvent{e})
	if err != nil {
		t.Fatal(err)
	}
	linked := exampleQuery("select a", store.QuerySlow, now)
	linked.CorrelationID, linked.Release, linked.Source = "req-42", "1.2", store.QuerySource{Kind: "request", Name: "GET /a"}
	ingestCalls(t, st, p.ID, store.TelemetryBatch{
		Queries: []store.NewQueryCount{shapeCount("select a", 3, 250_000, now)},
		QuerySamples: []store.NewQuerySample{
			linked, exampleQuery("select a", store.QueryRepeated, now.Add(-time.Second)), exampleQuery("select a", store.QuerySlow, now.Add(-2*time.Second)),
			exampleQuery("select b", store.QuerySlow, now),
		},
	})
	shapes, _, err := st.QueryShapes(ctx, store.TelemetryScope{}, store.RequestWindow{Days: 7}, store.QueryList{StatsQuery: store.StatsQuery{Limit: 1}})
	if err != nil || len(shapes) != 1 {
		t.Fatalf("shapes = %+v, %v", shapes, err)
	}
	f := store.QuerySampleFilter{Shape: shapes[0].ID, Window: store.RequestWindow{Days: 7}, PerPage: 2}
	page, err := st.QuerySamples(ctx, f)
	if err != nil || len(page.Samples) != 2 || !page.HasNext {
		t.Fatalf("page 1 = %+v, %v", page, err)
	}
	if s := page.Samples[0]; s.IssueID != res[0].IssueID || s.Release != "1.2" || s.Source != linked.Source || s.Times != 1 {
		t.Errorf("first = %+v", s)
	}
	if s := page.Samples[1]; s.Kind != store.QueryRepeated || s.Times != 30 || s.IssueID != 0 {
		t.Errorf("second = %+v", s)
	}
	f.Page = 2
	if page, _ := st.QuerySamples(ctx, f); len(page.Samples) != 1 || page.HasNext {
		t.Errorf("page 2 = %+v", page)
	}
	f.Page, f.Kind, f.ProjectID, f.Environment = 1, store.QueryRepeated, p.ID, "production"
	if page, _ := st.QuerySamples(ctx, f); len(page.Samples) != 1 {
		t.Errorf("repeated = %+v", page)
	}
	f.Environment = "staging"
	if page, _ := st.QuerySamples(ctx, f); len(page.Samples) != 0 {
		t.Errorf("staging = %+v", page)
	}
}

func TestQueryPagesUseTheirIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	month := store.RequestWindow{Days: 30}
	for name, sc := range map[string]store.TelemetryScope{"all": {}, "project": {ProjectID: 1, Environment: "production"}} {
		for what, explain := range map[string]func() ([]string, error){
			"days": func() ([]string, error) { return st.ExplainQueryOverview(ctx, sc, month, 0) },
			"minutes": func() ([]string, error) {
				return st.ExplainQueryOverview(ctx, sc, store.RequestWindow{Recent: time.Hour}, 0)
			},
			"shapes": func() ([]string, error) {
				return st.ExplainQueryShapes(ctx, sc, month, store.QueryList{StatsQuery: store.StatsQuery{Limit: 50}})
			},
			"shapes by text": func() ([]string, error) {
				return st.ExplainQueryShapes(ctx, sc, month, store.QueryList{StatsQuery: store.StatsQuery{Sort: store.SortQuery, Limit: 50}, Connection: "mysql"})
			},
			"sources": func() ([]string, error) {
				return st.ExplainQuerySources(ctx, sc, month, store.QueryList{StatsQuery: store.StatsQuery{Limit: 50}})
			},
			"shape": func() ([]string, error) { return st.ExplainQueryOverview(ctx, sc, month, 7) },
			"samples": func() ([]string, error) {
				return st.ExplainQuerySamples(ctx, store.QuerySampleFilter{TelemetryScope: sc, Shape: 7, Window: month, Kind: store.QuerySlow})
			},
		} {
			plan, err := explain()
			if err != nil {
				t.Fatalf("%s/%s: %v", name, what, err)
			}
			text := strings.Join(plan, "\n")
			if strings.Contains(text, "SCAN app_") || strings.Contains(text, "SCAN s") || strings.Contains(text, "SCAN c") || strings.Contains(text, "SCAN q") {
				t.Errorf("%s/%s reads a whole table:\n%s", name, what, text)
			}
			want := map[string]string{"shape": "idx_app_query_daily_counts_shape", "shapes": "idx_app_query_daily_counts_shape", "shapes by text": "idx_app_query_daily_counts_shape", "samples": "idx_app_query_samples_shape"}[what]
			if !strings.Contains(text, want) {
				t.Errorf("%s/%s should use %s:\n%s", name, what, want, text)
			}
		}
	}
}

func TestSweepPrunesQueries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, db := openStoreWithDB(t)
	p, _ := testutil.NewProjectKey(t, st, "Shop")
	now := time.Now().UTC()
	for i, ago := range []time.Duration{time.Hour, 72 * time.Hour, 40 * 24 * time.Hour} {
		at := now.Add(-ago)
		sql := fmt.Sprintf("select only%d", i)
		ingestCalls(t, st, p.ID, store.TelemetryBatch{
			Queries:      []store.NewQueryCount{shapeCount("select always", 1, 5, at), shapeCount(sql, 1, 5, at)},
			QueryMinutes: []store.NewQueryMinute{{Environment: "production", Connection: "mysql", At: at, QueryCounts: queryTotal(1, 5)}},
			QuerySources: []store.NewQuerySource{sourceCount("request", "GET /", 1, 1, at)},
			QuerySamples: []store.NewQuerySample{exampleQuery(sql, store.QuerySlow, at)},
		})
	}
	deleted, err := st.Sweep(ctx, store.Retention{ShortHours: 48, IssueDays: 30}, store.SweepOptions{Batch: 1, Pause: -1})
	if err != nil {
		t.Fatal(err)
	}
	for table, n := range map[string]int64{
		"app_query_minute_totals": 2, "app_query_samples": 2, "app_query_daily_counts": 2,
		"app_query_daily_totals": 1, "app_query_source_daily_counts": 1, "app_query_shapes": 1,
	} {
		if deleted[table] != n {
			t.Errorf("deleted %d rows of %s, want %d", deleted[table], table, n)
		}
	}
	if got := rows(t, db, `SELECT sql FROM app_query_shapes ORDER BY sql`); !slices.Equal(got, []string{"select always", "select only0", "select only1"}) {
		t.Errorf("kept %v", got)
	}
}

// The table is ordered by a p95 worked out in SQL, which must be the one shown.
func TestQueriesAreOrderedByTheP95Shown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	p, _ := testutil.NewProjectKey(t, st, "Shop")
	now := time.Now().UTC()
	var b store.TelemetryBatch
	for i := range 60 { // totals and shapes of distribution that vary, in a fixed way
		c := shapeCount(fmt.Sprintf("select %d", i), 1, 1000, now)
		c.QueryCounts = store.QueryCounts{}
		top := i % len(c.D)
		for j := 0; j <= top; j++ {
			c.D[j] = int64((i*7+j*13)%19 + 1)
			c.Queries += c.D[j]
		}
		c.MaxUs = 11_000_000 + int64(i)
		if top < len(store.QueryBucketBounds) {
			c.MaxUs = store.QueryBucketBounds[top] - int64(i%3)
		}
		c.TotalUs = c.MaxUs
		b.Queries = append(b.Queries, c)
	}
	ingestCalls(t, st, p.ID, b)
	shapes, _, err := st.QueryShapes(ctx, store.TelemetryScope{}, store.RequestWindow{Days: 7}, store.QueryList{StatsQuery: store.StatsQuery{Sort: store.SortP95, Limit: 100}})
	if err != nil || len(shapes) != 60 || shapes[0].P95Us() <= shapes[59].P95Us() {
		t.Fatalf("%d shapes, %v", len(shapes), err)
	}
	for i := 1; i < len(shapes); i++ {
		if shapes[i].P95Us() > shapes[i-1].P95Us() {
			t.Errorf("%s with %d comes after %s with %d", shapes[i].SQL, shapes[i].P95Us(), shapes[i-1].SQL, shapes[i-1].P95Us())
		}
	}
}
