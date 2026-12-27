package integration

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// requestTotal is n successful requests of ms each.
func requestTotal(n, ms int64) store.RequestCounts {
	c := store.RequestCounts{OK: n, TotalMs: n * ms, MaxMs: ms}
	c.D[3] = n
	return c
}

func routeCount(route string, n, ms int64, at time.Time) store.NewRequestCount {
	return store.NewRequestCount{Environment: "production", Method: "GET", Route: route, At: at, RequestCounts: requestTotal(n, ms)}
}

func exampleRequest(route, kind string, at time.Time) store.NewRequestSample {
	s := store.NewRequestSample{Environment: "production", Method: "GET", Route: route, Status: 200, Kind: kind, DurationMs: 1500, At: at}
	if kind == store.RequestFailed {
		s.Status = 500
	}
	return s
}

func TestRequestsAreTotalled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, db := openStoreWithDB(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	billing, _ := testutil.NewProjectKey(t, st, "Billing")
	noon := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour) // yesterday

	failed := routeCount("/orders/{order}", 0, 0, noon)
	failed.ClientError, failed.ServerError, failed.TotalMs, failed.MaxMs = 2, 1, 900, 700
	failed.D[6] = 3
	notFound := routeCount(store.RequestNotFound, 5, 2, noon)
	notFound.Method = ""
	batch := store.TelemetryBatch{
		BatchID: testutil.NewEventID(),
		Requests: []store.NewRequestCount{
			routeCount("/orders/{order}", 4, 100, noon), failed, notFound,
			routeCount("/orders/{order}", 1, 100, noon.Add(12*time.Hour)), // midnight: the next day
		},
		RequestMinutes: []store.NewRequestMinute{
			{Environment: "production", At: noon.Add(59 * time.Second), RequestCounts: requestTotal(4, 100)},
			{Environment: "production", At: noon.Add(60 * time.Second), RequestCounts: requestTotal(1, 100)},
		},
		RequestSamples: []store.NewRequestSample{exampleRequest("/orders/{order}", store.RequestFailed, noon)},
	}
	for i := range 2 { // the SDK's retry counts once
		if dup, _, err := st.IngestTelemetry(ctx, shop.ID, batch); err != nil || dup != (i == 1) {
			t.Fatalf("ingest %d: duplicate %v, %v", i, dup, err)
		}
	}
	ingestCalls(t, st, shop.ID, store.TelemetryBatch{Requests: []store.NewRequestCount{routeCount("/orders/{order}", 1, 3000, noon.Add(time.Hour))}})
	ingestCalls(t, st, billing.ID, store.TelemetryBatch{Requests: []store.NewRequestCount{routeCount("/invoices", 7, 10, noon)}})

	day := noon.Unix() / 86400
	want := []string{
		fmt.Sprintf("%d|(not found)||5|5|0|0|10|2|5|0", day),
		fmt.Sprintf("%d|/orders/{order}|GET|8|5|2|1|4300|3000|5|3", day),
		fmt.Sprintf("%d|/orders/{order}|GET|1|1|0|0|100|100|1|0", day+1),
	}
	const cols = `requests, ok, client_error, server_error, total_ms, max_ms, d3, d6`
	if got := rows(t, db, `SELECT day, route, method, `+cols+` FROM app_request_daily_counts WHERE project_id = ? ORDER BY day, route`, shop.ID); !slices.Equal(got, want) {
		t.Errorf("per route:\n%v\nwant\n%v", got, want)
	}
	want = []string{fmt.Sprintf("%d|13|10|2|1|4310|3000|10|3", day), fmt.Sprintf("%d|1|1|0|0|100|100|1|0", day+1)}
	if got := rows(t, db, `SELECT day, `+cols+` FROM app_request_daily_totals WHERE project_id = ? ORDER BY day`, shop.ID); !slices.Equal(got, want) {
		t.Errorf("per day:\n%v\nwant\n%v", got, want)
	}
	want = []string{fmt.Sprintf("%d|4", noon.UnixMilli()), fmt.Sprintf("%d|1", noon.Add(time.Minute).UnixMilli())}
	if got := rows(t, db, `SELECT minute, requests FROM app_request_minute_totals ORDER BY minute`); !slices.Equal(got, want) {
		t.Errorf("per minute: %v, want %v", got, want)
	}
	if envs, err := st.KnownEnvironments(ctx, shop.ID); err != nil || !slices.Contains(envs, "production") {
		t.Errorf("environments = %v, %v", envs, err)
	}
}

func TestRequestCaps(t *testing.T) {
	t.Parallel()
	st, db := openStoreWithDB(t)
	p, _ := testutil.NewProjectKey(t, st, "Shop")
	noon := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)

	for from := 0; from < store.RequestRouteCap+100; from += 500 {
		var b store.TelemetryBatch
		for i := from; i < min(from+500, store.RequestRouteCap+100); i++ {
			b.Requests = append(b.Requests, routeCount(fmt.Sprintf("/r%d", i), 1, 5, noon))
		}
		ingestCalls(t, st, p.ID, b)
	}
	nf := routeCount(store.RequestNotFound, 3, 5, noon)
	nf.Method = ""
	ingestCalls(t, st, p.ID, store.TelemetryBatch{
		// A known route and the not-found group still count as themselves.
		Requests:       []store.NewRequestCount{routeCount("/r1", 1, 5, noon), nf},
		RequestSamples: []store.NewRequestSample{exampleRequest("/brand-new", store.RequestSlow, noon)},
	})
	want := []string{"(not found)||3", "(other)||100", "/r1|GET|2"}
	if got := rows(t, db, `SELECT route, method, requests FROM app_request_daily_counts WHERE route IN ('(other)', '(not found)', '/r1') ORDER BY route`); !slices.Equal(got, want) {
		t.Errorf("past the cap: %v, want %v", got, want)
	}
	if got := rows(t, db, `SELECT COUNT(*) FROM app_request_daily_counts`); got[0] != fmt.Sprint(store.RequestRouteCap+2) {
		t.Errorf("%s rows stored", got[0])
	}
	if got := rows(t, db, `SELECT route FROM app_request_samples`); !slices.Equal(got, []string{store.RequestOther}) {
		t.Errorf("an example of a route past the cap is stored under %v", got)
	}

	// Examples: random ones don't take the places of failures, in one batch or over several.
	for range 3 {
		var b store.TelemetryBatch
		for range 20 {
			b.RequestSamples = append(b.RequestSamples, exampleRequest("/r7", store.RequestSampled, noon), exampleRequest("/r7", store.RequestSlow, noon))
		}
		for range 6 {
			b.RequestSamples = append(b.RequestSamples, exampleRequest("/r7", store.RequestFailed, noon))
		}
		ingestCalls(t, st, p.ID, b)
	}
	want = []string{"failed|10", "sampled|5", "slow|5"}
	perKind := `SELECT kind, COUNT(*) FROM app_request_samples WHERE route = '/r7' GROUP BY kind ORDER BY kind`
	if got := rows(t, db, perKind); !slices.Equal(got, want) {
		t.Errorf("examples of one route = %v, want %v", got, want)
	}
	// And per project.
	var b store.TelemetryBatch
	for i := range 300 {
		for range 4 {
			b.RequestSamples = append(b.RequestSamples, exampleRequest(fmt.Sprintf("/r%d", i), store.RequestFailed, noon))
		}
	}
	ingestCalls(t, st, p.ID, b)
	if got := rows(t, db, `SELECT COUNT(*) FROM app_request_samples WHERE kind = 'failed'`); got[0] != fmt.Sprint(store.RequestProjectSampleCap/2) {
		t.Errorf("%s failed examples in a day", got[0])
	}
	// The next day has places of its own.
	ingestCalls(t, st, p.ID, store.TelemetryBatch{RequestSamples: []store.NewRequestSample{exampleRequest("/r7", store.RequestFailed, noon.Add(13*time.Hour))}})
	if got := rows(t, db, perKind); got[0] != "failed|11" {
		t.Errorf("after midnight: %v", got)
	}
}

func TestRequestStats(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	billing, _ := testutil.NewProjectKey(t, st, "Billing")
	now := time.Date(2026, 12, 14, 10, 17, 20, 0, time.UTC)
	st.SetClock(func() time.Time { return now })

	broken := routeCount("/checkout", 5, 100, now)
	broken.ServerError, broken.Method = 2, "POST"
	broken.D[3] += 2
	staging := routeCount("/orders/100%_off", 1, 9000, now)
	staging.Environment = "staging"
	staging.D = [len(staging.D)]int64{len(staging.D) - 1: 1} // over the last bound
	ingestCalls(t, st, shop.ID, store.TelemetryBatch{
		Requests: []store.NewRequestCount{
			routeCount("/orders", 50, 20, now), broken, staging,
			routeCount("/orders", 10, 20, now.AddDate(0, 0, -1)),
			routeCount("/orders", 10, 20, now.AddDate(0, 0, -7)), // outside 7 days
		},
		RequestMinutes: []store.NewRequestMinute{
			{Environment: "production", At: now, RequestCounts: requestTotal(3, 50)},
			{Environment: "production", At: now.Add(3 * time.Minute), RequestCounts: requestTotal(1, 50)}, // a clock ahead
			{Environment: "production", At: now.Add(-59 * time.Minute), RequestCounts: requestTotal(2, 50)},
			{Environment: "production", At: now.Add(-61 * time.Minute), RequestCounts: requestTotal(4, 50)},
		},
	})
	ingestCalls(t, st, billing.ID, store.TelemetryBatch{Requests: []store.NewRequestCount{routeCount("/orders", 100, 20, now)}})

	week, hour, day := store.RequestWindow{Days: 7}, store.RequestWindow{Recent: time.Hour}, store.RequestWindow{Recent: 24 * time.Hour}
	sc := store.TelemetryScope{ProjectID: shop.ID}
	sum, trend, err := st.RequestOverview(ctx, sc, week, store.RequestRoute{})
	if err != nil || sum.Requests() != 68 || sum.ServerError != 2 || len(trend) != 7 || trend[6].Requests() != 58 || trend[5].Requests() != 10 {
		t.Errorf("week = %+v, %d steps, %v", sum, len(trend), err)
	}
	sum, trend, err = st.RequestOverview(ctx, sc, hour, store.RequestRoute{})
	if err != nil || sum.Requests() != 6 || len(trend) != 60 || trend[59].Requests() != 4 || trend[0].Requests() != 2 {
		t.Errorf("hour = %+v, %d steps, %v", sum, len(trend), err)
	}
	sum, trend, err = st.RequestOverview(ctx, sc, day, store.RequestRoute{})
	if err != nil || sum.Requests() != 10 || len(trend) != 48 || trend[47].Requests() != 4 || trend[45].Requests() != 6 {
		t.Errorf("day = %+v, %d steps, %v", sum, len(trend), err)
	}
	sum, _, err = st.RequestOverview(ctx, store.TelemetryScope{}, week, store.RequestRoute{Method: "GET", Route: "/orders"})
	if err != nil || sum.Requests() != 160 {
		t.Errorf("one route, all projects = %+v, %v", sum, err)
	}
	if sum, _, err := st.RequestOverview(ctx, sc, week, store.RequestRoute{Method: "PUT", Route: "/orders"}); err != nil || sum.Requests() != 0 {
		t.Errorf("another method = %+v, %v", sum, err)
	}

	names := func(q store.StatsQuery, sc store.TelemetryScope, w store.RequestWindow) string {
		t.Helper()
		if q.Limit == 0 {
			q.Limit = 50
		}
		list, total, err := st.RequestRoutes(ctx, sc, w, q)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{fmt.Sprint(total)}
		for _, r := range list {
			out = append(out, r.Method+r.Route)
		}
		return strings.Join(out, " ")
	}
	for _, tc := range []struct {
		q    store.StatsQuery
		want string
	}{
		{store.StatsQuery{}, "3 POST/checkout GET/orders GET/orders/100%_off"},
		{store.StatsQuery{Sort: store.SortBusiest}, "3 GET/orders POST/checkout GET/orders/100%_off"},
		{store.StatsQuery{Sort: store.SortSlowest}, "3 GET/orders/100%_off POST/checkout GET/orders"},
		{store.StatsQuery{Sort: store.SortBusiest, Asc: true}, "3 GET/orders/100%_off POST/checkout GET/orders"},
		{store.StatsQuery{Sort: store.SortP95}, "3 GET/orders/100%_off POST/checkout GET/orders"},
		{store.StatsQuery{Sort: store.SortP95, Asc: true}, "3 GET/orders POST/checkout GET/orders/100%_off"},
		{store.StatsQuery{Sort: store.SortOK}, "3 GET/orders POST/checkout GET/orders/100%_off"},
		{store.StatsQuery{Sort: store.SortClientError}, "3 GET/orders POST/checkout GET/orders/100%_off"}, // a tie: the busiest first
		{store.StatsQuery{Sort: store.SortMethod}, "3 POST/checkout GET/orders GET/orders/100%_off"},
		{store.StatsQuery{Sort: store.SortRoute, Asc: true}, "3 POST/checkout GET/orders GET/orders/100%_off"},
		{store.StatsQuery{Sort: "nonsense"}, "3 POST/checkout GET/orders GET/orders/100%_off"},
		{store.StatsQuery{Search: "ORDERS"}, "2 GET/orders GET/orders/100%_off"},
		{store.StatsQuery{Search: "post /check"}, "1 POST/checkout"},
		{store.StatsQuery{Search: "%_"}, "1 GET/orders/100%_off"},
		{store.StatsQuery{Search: "nope"}, "0"},
		{store.StatsQuery{Limit: 1}, "3 POST/checkout"},
		{store.StatsQuery{Limit: 1, Offset: 1}, "3 GET/orders"},
		{store.StatsQuery{Limit: 2, Offset: 2}, "3 GET/orders/100%_off"},
		{store.StatsQuery{Limit: 1, Offset: 1, Search: "orders", Sort: store.SortSlowest}, "2 GET/orders"},
		{store.StatsQuery{Limit: 2, Offset: 4}, "0"}, // past the last one
	} {
		if got := names(tc.q, sc, week); got != tc.want {
			t.Errorf("%+v: %s, want %s", tc.q, got, tc.want)
		}
	}
	if got := names(store.StatsQuery{}, store.TelemetryScope{ProjectID: shop.ID, Environment: "staging"}, hour); got != "1 GET/orders/100%_off" {
		t.Errorf("staging: %s", got)
	}
	if from := hour.RoutesFrom(now); !from.Equal(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("the hour's routes start at %v", from)
	}
	if from := day.RoutesFrom(now); !from.Equal(time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("the day's routes start at %v", from)
	}
}

func TestRequestSamplesAreListed(t *testing.T) {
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
	linked := exampleRequest("/orders", store.RequestFailed, now.Add(-time.Second))
	linked.CorrelationID, linked.Release = "req-42", "1.2"
	ingestCalls(t, st, p.ID, store.TelemetryBatch{RequestSamples: []store.NewRequestSample{
		linked, exampleRequest("/orders", store.RequestSlow, now.Add(-time.Minute)), exampleRequest("/orders", store.RequestSampled, now.Add(-2*time.Minute)),
		exampleRequest("/other", store.RequestFailed, now),
	}})
	f := store.RequestSampleFilter{RequestRoute: store.RequestRoute{Method: "GET", Route: "/orders"}, Window: store.RequestWindow{Days: 7}, PerPage: 2}
	page, err := st.RequestSamples(ctx, f)
	if err != nil || len(page.Samples) != 2 || !page.HasNext {
		t.Fatalf("page 1 = %+v, %v", page, err)
	}
	if s := page.Samples[0]; s.IssueID != res[0].IssueID || s.Status != 500 || s.Release != "1.2" || s.ProjectID != p.ID {
		t.Errorf("first = %+v", s)
	}
	f.Page = 2
	if page, _ := st.RequestSamples(ctx, f); len(page.Samples) != 1 || page.HasNext || page.Samples[0].Kind != store.RequestSampled || page.Samples[0].IssueID != 0 {
		t.Errorf("page 2 = %+v", page)
	}
	f.Page, f.Kind, f.ProjectID, f.Environment = 1, store.RequestSlow, p.ID, "production"
	if page, _ := st.RequestSamples(ctx, f); len(page.Samples) != 1 {
		t.Errorf("slow = %+v", page)
	}
	f.Environment = "staging"
	if page, _ := st.RequestSamples(ctx, f); len(page.Samples) != 0 {
		t.Errorf("staging = %+v", page)
	}
}

func TestRequestQueriesUseTheirIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	route := store.RequestRoute{Method: "GET", Route: "/orders"}
	for name, sc := range map[string]store.TelemetryScope{"all": {}, "project": {ProjectID: 1, Environment: "production"}} {
		plans := map[string]func() ([]string, error){
			"days": func() ([]string, error) {
				return st.ExplainRequestOverview(ctx, sc, store.RequestWindow{Days: 30}, store.RequestRoute{})
			},
			"minutes": func() ([]string, error) {
				return st.ExplainRequestOverview(ctx, sc, store.RequestWindow{Recent: time.Hour}, store.RequestRoute{})
			},
			"routes": func() ([]string, error) {
				return st.ExplainRequestRoutes(ctx, sc, store.RequestWindow{Days: 30}, store.StatsQuery{Limit: 50, Offset: 50})
			},
			"route": func() ([]string, error) {
				return st.ExplainRequestOverview(ctx, sc, store.RequestWindow{Days: 30}, route)
			},
			"samples": func() ([]string, error) {
				return st.ExplainRequestSamples(ctx, store.RequestSampleFilter{TelemetryScope: sc, RequestRoute: route, Window: store.RequestWindow{Days: 30}, Kind: store.RequestSlow})
			},
		}
		for what, explain := range plans {
			plan, err := explain()
			if err != nil {
				t.Fatalf("%s/%s: %v", name, what, err)
			}
			text := strings.Join(plan, "\n")
			if strings.Contains(text, "SCAN app_") || strings.Contains(text, "SCAN s") {
				t.Errorf("%s/%s reads a whole table:\n%s", name, what, text)
			}
			want := map[string]string{"route": "idx_app_request_daily_counts_route", "samples": "idx_app_request_samples_route"}[what]
			if !strings.Contains(text, want) {
				t.Errorf("%s/%s should use %s:\n%s", name, what, want, text)
			}
		}
	}
}

func TestSweepPrunesRequests(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, db := openStoreWithDB(t)
	p, _ := testutil.NewProjectKey(t, st, "Shop")
	now := time.Now().UTC()
	for _, ago := range []time.Duration{time.Hour, 72 * time.Hour, 40 * 24 * time.Hour} {
		at := now.Add(-ago)
		b := store.TelemetryBatch{
			Requests:       []store.NewRequestCount{routeCount("/orders", 1, 5, at)},
			RequestMinutes: []store.NewRequestMinute{{Environment: "production", At: at, RequestCounts: requestTotal(1, 5)}},
		}
		for _, k := range store.RequestKinds {
			b.RequestSamples = append(b.RequestSamples, exampleRequest("/orders", k, at))
		}
		ingestCalls(t, st, p.ID, b)
	}
	policy := store.Retention{ShortHours: 48, IssueDays: 30}
	deleted, err := st.Sweep(ctx, policy, store.SweepOptions{Batch: 1, Pause: -1})
	if err != nil {
		t.Fatal(err)
	}
	for table, n := range map[string]int64{"app_request_minute_totals": 2, "app_request_samples": 5, "app_request_daily_counts": 1, "app_request_daily_totals": 1} {
		if deleted[table] != n {
			t.Errorf("deleted %d rows of %s, want %d", deleted[table], table, n)
		}
	}
	if got := rows(t, db, `SELECT kind, COUNT(*) FROM app_request_samples GROUP BY kind ORDER BY kind`); !slices.Equal(got, []string{"failed|2", "sampled|1", "slow|1"}) {
		t.Errorf("kept %v", got)
	}
}
