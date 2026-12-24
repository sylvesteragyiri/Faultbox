package feature

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// queriesPayload is 40 runs of one query in one request, one of them slow,
// as the SDK sends them.
func queriesPayload(sql, connection string) map[string]any {
	now := time.Now().UTC()
	at := now.Format(time.RFC3339Nano)
	totals := func() map[string]any {
		return map[string]any{
			"timestamp": at, "connection": connection, "count": 40, "total_us": 180_000, "max_us": 141_000,
			"buckets": []int{0, 39, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0},
		}
	}
	query := totals()
	query["sql"], query["repeated"], query["max_repeats"] = sql, 1, 40
	sample := func(kind string, us, times int) map[string]any {
		return map[string]any{
			"timestamp": at, "kind": kind, "connection": connection, "sql": sql, "duration_us": us, "times": times,
			"origin": "app/Models/User.php:42", "source_kind": "request", "source": "GET /users", "correlation_id": "req-42",
		}
	}
	return map[string]any{
		"batch_id": testutil.NewEventID(), "environment": "production", "release": "1.2",
		"queries": []any{query}, "query_minutes": []any{totals()},
		"query_sources": []any{map[string]any{"timestamp": at, "kind": "request", "name": "GET /users", "runs": 1, "queries": 40, "total_us": 180_000, "max_queries": 40}},
		"query_samples": []any{sample("slow", 141_000, 1), sample("repeated", 180_000, 40)},
	}
}

func shapeURL(t *testing.T, a *testutil.App, search string) string {
	t.Helper()
	list, _, err := a.Store().QueryShapes(context.Background(), store.TelemetryScope{}, store.RequestWindow{Days: 30}, store.StatsQuery{Search: search, Limit: 1})
	if err != nil || len(list) != 1 {
		t.Fatalf("no query matches %q: %v", search, err)
	}
	return "/queries/" + strconv.FormatInt(list[0].ID, 10)
}

func TestQueriesAreAcceptedAndMasked(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	body := testutil.MustJSON(t, queriesPayload("select * from users where email = 'hunter2@example.com' and id = 981", "mysql"))
	if resp := a.Post(telemetryPath, key, body); resp.StatusCode != http.StatusAccepted || !contains(resp.Body, `"status":"accepted","count":5`) {
		t.Fatalf("accept: %d %s", resp.StatusCode, resp.Body)
	}
	if resp := a.Post(telemetryPath, key, body); !contains(resp.Body, `"status":"duplicate"`) {
		t.Fatalf("retry: %s", resp.Body)
	}
	a.LoginAdmin()
	for _, path := range []string{"/queries", shapeURL(t, a, "users")} {
		if body := a.Get(path).Body; contains(body, "hunter2") || contains(body, "981") || !contains(body, "where email = ? and id = ?") {
			t.Errorf("%s should show the statement without its values", path)
		}
	}
	resp := a.Post(telemetryPath, key, testutil.MustJSON(t, queriesPayload("select 1", "mysql://root:hunter2@db")))
	if resp.StatusCode != http.StatusUnprocessableEntity || !contains(resp.Body, "queries[0].connection") || contains(resp.Body, "hunter2") {
		t.Fatalf("a DSN as connection: %d %s", resp.StatusCode, resp.Body)
	}
}

func TestQueriesPageBeforeAnyQueries(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	if resp := a.Get("/queries"); contains(resp.Body, "FAULTBOX_QUERIES_ENABLED") {
		t.Error("the page should need a login")
	}
	a.LoginAdmin()
	body := a.Get("/queries").Body
	for _, want := range []string{"<h1>Queries</h1>", "Nothing yet", "FAULTBOX_QUERIES_ENABLED", `href="/queries" aria-current="page"`} {
		if !contains(body, want) {
			t.Errorf("empty page is missing %q", want)
		}
	}
	for _, unwanted := range []string{"metric-chart-value", "stats-rows", "range-nav"} { // no invented numbers
		if contains(body, unwanted) {
			t.Errorf("empty page shows %q", unwanted)
		}
	}
	if body := a.Get("/queries?range=1h").Body; !contains(body, "No queries in the last hour") || !contains(body, `href="/queries">Show the last 30 days`) {
		t.Error("an empty short range should offer the longest one")
	}
	for _, bad := range []string{"/queries/1", "/queries/0", "/queries/-4", "/queries/abc"} {
		if resp := a.Get(bad); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", bad, resp.StatusCode)
		}
	}
}

func TestQueriesAppearOnTheirPages(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	shop, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	_, billingKey := testutil.NewProjectKey(t, a.Store(), "Billing")
	sendOutgoing(t, a, key, queriesPayload("select * from `users` where `team_id` = ?", "mysql"))
	sendOutgoing(t, a, billingKey, queriesPayload("select * from `invoices` where `a` < ?", "tenant"))
	event := testutil.Stamp(testutil.Fixture(t, "model_not_found")) // from the examples' request
	event["correlation_id"] = "req-42"
	a.PostEvent(eventsPath, key, event)
	a.WaitProcessed()
	a.LoginAdmin()

	for _, rg := range []string{"", "?range=1h", "?range=24h", "?range=7d", "?range=nonsense"} {
		body := a.Get("/queries" + rg).Body
		for _, want := range []string{"from `users`", "`a` &lt; ?", "app/Models/User.php:42", "N+1? ×40",
			`<strong class="metric-chart-value">80</strong>`, "2 (2.5%)", "Over 100 ms: 2", "Average: 4.5 ms · p95: 1 ms", `<span class="mono">tenant</span>`, "50%"} {
			if !contains(body, want) {
				t.Errorf("/queries%s is missing %q", rg, want)
			}
		}
		if short := rg == "?range=1h" || rg == "?range=24h"; short != contains(body, "Totalled per day") {
			t.Errorf("/queries%s: only a short range explains which days its table covers", rg)
		}
	}
	users := shapeURL(t, a, "users")
	if body := a.Get("/queries?range=7d").Body; !contains(body, `href="`+users+`?range=7d"`) {
		t.Error("query links should keep a range of days")
	}
	if body := a.Get("/queries?q=INVOICES&sort=slowest").Body; contains(body, "from `users`") || !contains(body, "from `invoices`") {
		t.Error("the search should narrow the table")
	}
	if body := a.Get("/queries?q=%3Cscript%3E").Body; !contains(body, "Nothing matches") || contains(body, "<script>”") {
		t.Error("an unmatched search should say so, escaped")
	}
	body := a.Get("/queries?view=sources").Body
	for _, want := range []string{"GET /users", "Queries per run", `name="view" value="sources"`, `value="queries" checked`} {
		if !contains(body, want) {
			t.Errorf("the sources tab is missing %q", want)
		}
	}

	// One query: its totals, its examples and the issue from the same request.
	body = a.Get(users).Body
	for _, want := range []string{"from `users`", `<strong class="metric-chart-value">40</strong>`, "Possible N+1", "Repeated ×40", ">Slow</span>", "141 ms", "GET /users", "req-42", "Issue from the same request", "in Shop"} {
		if !contains(body, want) {
			t.Errorf("query page is missing %q", want)
		}
	}
	if contains(body, "invoices") || contains(body, "1 hour") {
		t.Error("the query page should only show its query, over ranges of days")
	}
	if body := a.Get(users + "?kind=slow").Body; contains(body, "Repeated ×40") || !contains(body, "141 ms") {
		t.Error("the filter should leave only slow examples")
	}
	if body := a.Get(users + "?page=5").Body; !contains(body, "No examples stored") {
		t.Error("a page past the last should be empty")
	}

	// Filters swap only the examples.
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, a.Server.URL+users+"?kind=repeated", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "sample-results")
	if part := testutil.Do(t, a.Client, req).Body; contains(part, "<html") || !contains(part, `id="sample-results"`) || !contains(part, "Repeated ×40") {
		t.Error("a filter change should return just the examples")
	}

	// The project switcher applies to the list, and from one query leads back to it.
	resp := a.PostForm("/scope", url.Values{"project": {strconv.FormatInt(shop.ID, 10)}, "next": {users}}, a.CSRF("/queries"))
	if loc := resp.Header.Get("Location"); loc != "" && loc != "/queries" {
		t.Errorf("switching project on a query page leads to %q", loc)
	}
	if body := a.Get("/queries").Body; contains(body, "invoices") || !contains(body, "in Shop") || !contains(body, `<strong class="metric-chart-value">40</strong>`) {
		t.Error("the Queries page should follow the project switcher")
	}
}
