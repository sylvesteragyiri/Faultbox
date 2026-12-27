package feature

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// requestsPayload is 4 requests to one route, one of them failed, as the SDK
// sends them.
func requestsPayload(method, route string) map[string]any {
	now := time.Now().UTC()
	totals := func(at time.Time) map[string]any {
		return map[string]any{
			"timestamp": at.Format(time.RFC3339Nano), "ok": 2, "client_error": 1, "server_error": 1, "total_ms": 2100, "max_ms": 1800,
			"buckets": []int{0, 0, 0, 3, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0},
		}
	}
	item := totals(now)
	item["method"], item["route"] = method, route
	return map[string]any{
		"batch_id": testutil.NewEventID(), "environment": "production", "release": "1.2",
		"requests": []any{item}, "request_minutes": []any{totals(now)},
		"request_samples": []any{map[string]any{
			"timestamp": now.Format(time.RFC3339Nano), "method": method, "route": route, "status": 503, "kind": "failed",
			"duration_ms": 1800, "correlation_id": "req-42",
		}},
	}
}

func routeURL(method, route string) string {
	v := url.Values{"route": {route}}
	if method != "" {
		v.Set("method", method)
	}
	return "/requests/route?" + v.Encode()
}

func TestRequestsAreAcceptedAndValidated(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	body := testutil.MustJSON(t, requestsPayload("GET", "/bookings/{id}"))
	if resp := a.Post(telemetryPath, key, body); resp.StatusCode != http.StatusAccepted || !contains(resp.Body, `"status":"accepted","count":3`) {
		t.Fatalf("accept: %d %s", resp.StatusCode, resp.Body)
	}
	if resp := a.Post(telemetryPath, key, body); !contains(resp.Body, `"status":"duplicate"`) {
		t.Fatalf("retry: %s", resp.Body)
	}
	resp := a.Post(telemetryPath, key, testutil.MustJSON(t, requestsPayload("GET", "/bookings/1?token=hunter2")))
	if resp.StatusCode != http.StatusUnprocessableEntity || !contains(resp.Body, "requests[0].route") || contains(resp.Body, "hunter2") {
		t.Fatalf("query string in a route: %d %s", resp.StatusCode, resp.Body)
	}
}

func TestRequestsPageBeforeAnyRequests(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	if resp := a.Get("/requests"); contains(resp.Body, "FAULTBOX_REQUESTS_ENABLED") {
		t.Error("the page should need a login")
	}
	a.LoginAdmin()
	body := a.Get("/requests").Body
	for _, want := range []string{"<h1>Requests</h1>", "Nothing yet", "FAULTBOX_REQUESTS_ENABLED", `href="/requests" aria-current="page"`} {
		if !contains(body, want) {
			t.Errorf("empty page is missing %q", want)
		}
	}
	for _, unwanted := range []string{"metric-chart-value", "table-results", "range-nav"} { // no invented numbers
		if contains(body, unwanted) {
			t.Errorf("empty page shows %q", unwanted)
		}
	}
	if body := a.Get("/requests?range=1h").Body; !contains(body, "No requests in the last hour") || !contains(body, `href="/requests">Show the last 30 days`) {
		t.Error("an empty short range should offer the longest one")
	}
	if resp := a.Get(routeURL("GET", "/nope")); resp.StatusCode != http.StatusOK || !contains(resp.Body, "No requests on this route in the last 30 days") {
		t.Errorf("unknown route: %d", resp.StatusCode)
	}
	for _, bad := range []string{"/requests/route", routeURL("GET", "/"+strings.Repeat("a", 300)), routeURL(strings.Repeat("A", 20), "/")} {
		if resp := a.Get(bad); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%.40s: %d", bad, resp.StatusCode)
		}
	}
}

func TestRequestsAppearOnTheirPages(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	shop, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	_, billingKey := testutil.NewProjectKey(t, a.Store(), "Billing")
	sendOutgoing(t, a, key, requestsPayload("GET", "/bookings/{id}"))
	sendOutgoing(t, a, key, requestsPayload("", "(not found)"))
	sendOutgoing(t, a, billingKey, requestsPayload("POST", "{tenant}.example.com/invoices"))
	event := testutil.Stamp(testutil.Fixture(t, "model_not_found")) // from the failed example's request
	event["correlation_id"] = "req-42"
	a.PostEvent(eventsPath, key, event)
	a.WaitProcessed()
	a.LoginAdmin()

	for _, rg := range []string{"", "?range=1h", "?range=24h", "?range=7d", "?range=nonsense"} {
		body := a.Get("/requests" + rg).Body
		for _, want := range []string{"/bookings/{id}", "{tenant}.example.com/invoices", "(not found)", "matched no route",
			`<strong class="metric-chart-value">12</strong>`, "3 (25%)", "5xx: 3", "Average: 525 ms · p95: 1.8 s", "</svg>3 routes</h2>", `aria-sort="descending"><a id="sort-failing"`} {
			if !contains(body, want) {
				t.Errorf("/requests%s is missing %q", rg, want)
			}
		}
		if short := rg == "?range=1h" || rg == "?range=24h"; short != contains(body, "Routes are totalled per day") {
			t.Errorf("/requests%s: only a short range explains which days its routes cover", rg)
		}
	}
	if body := a.Get("/requests?range=7d").Body; !contains(body, `href="/requests/route?method=GET&amp;range=7d&amp;route=%2Fbookings%2F%7Bid%7D"`) {
		t.Error("route links should keep a range of days")
	}
	if body := a.Get("/requests?q=INVOICES&sort=slowest").Body; contains(body, "/bookings/{id}") || !contains(body, "{tenant}.example.com/invoices") {
		t.Error("the search should narrow the routes table")
	}
	body := a.Get("/requests?q=bookings&sort=p95&range=7d").Body
	for _, want := range []string{
		"</svg>1 route</h2>", `aria-sort="descending" title="Approximate"><a id="sort-p95"`,
		`href="/requests?dir=asc&amp;q=bookings&amp;range=7d&amp;sort=p95"`, // the same column reverses
		`href="/requests?q=bookings&amp;range=7d&amp;sort=route"`,           // another starts its own way
		`href="/requests?q=bookings&amp;range=7d"`,                          // the default order
		`name="sort" value="p95"`, `name="range" value="7d"`,                // the search keeps them
	} {
		if !contains(body, want) {
			t.Errorf("the sorted table is missing %q", want)
		}
	}
	if body := a.Get("/requests?sort=route").Body; !contains(body, `aria-sort="ascending"><a id="sort-route"`) ||
		strings.Index(body, `title="(not found)"`) > strings.Index(body, `title="/bookings/{id}"`) {
		t.Error("paths should start with the first by name")
	}
	if body := a.Get("/requests?sort=nonsense&dir=up").Body; !contains(body, `aria-sort="descending"><a id="sort-failing"`) {
		t.Error("an unknown order should fall back to failures")
	}
	if body := a.Get("/requests?q=%3Cscript%3E").Body; !contains(body, "Nothing matches") || contains(body, "<script>”") {
		t.Error("an unmatched search should say so, escaped")
	}

	// One route: its totals, its example and the issue from the same request.
	body = a.Get(routeURL("GET", "/bookings/{id}")).Body
	for _, want := range []string{"GET /bookings/{id}</h1>", `<strong class="metric-chart-value">4</strong>`, ">503</span>", "1.8 s", "req-42", "Issue from the same request"} {
		if !contains(body, want) {
			t.Errorf("route page is missing %q", want)
		}
	}
	if contains(body, "invoices") || contains(body, "1 hour") {
		t.Error("the route page should only show its route, over ranges of days")
	}
	if body := a.Get(routeURL("GET", "/bookings/{id}") + "&kind=slow").Body; !contains(body, "No matching examples") {
		t.Error("no slow example was sent")
	}
	if body := a.Get(routeURL("", "(not found)")).Body; !contains(body, "turned away before routing") || !contains(body, ">503</span>") {
		t.Error("the not-found group should have a page")
	}

	// Filters swap only the examples.
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, a.Server.URL+routeURL("GET", "/bookings/{id}")+"&kind=failed", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "sample-results")
	if part := testutil.Do(t, a.Client, req).Body; contains(part, "<html") || !contains(part, `id="sample-results"`) || !contains(part, "req-42") {
		t.Error("a filter change should return just the examples")
	}

	// The project switcher applies to both pages.
	a.PostForm("/scope", url.Values{"project": {strconv.FormatInt(shop.ID, 10)}}, a.CSRF("/requests"))
	if body := a.Get("/requests").Body; contains(body, "invoices") || !contains(body, "in Shop") || !contains(body, `<strong class="metric-chart-value">8</strong>`) {
		t.Error("the Requests page should follow the project switcher")
	}
	if body := a.Get(routeURL("POST", "{tenant}.example.com/invoices")).Body; !contains(body, "No requests on this route") {
		t.Error("another project's route should be empty")
	}
}

func TestRoutesTableHasPages(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	payload := requestsPayload("GET", "/r/000")
	list := payload["requests"].([]any)
	for i := 1; i < 120; i++ {
		item := maps.Clone(list[0].(map[string]any))
		item["route"] = fmt.Sprintf("/r/%03d", i)
		list = append(list, item)
	}
	payload["requests"] = list
	sendOutgoing(t, a, key, payload)
	a.WaitProcessed()
	a.LoginAdmin()

	const next, prev = `rel="next"`, `rel="prev"`
	for _, tc := range []struct {
		query, first, last, shown string
		rows                      int
		next, prev                bool
	}{
		{"", "/r/000", "/r/049", "1–50 of 120 routes", 50, true, false},
		{"?page=2", "/r/050", "/r/099", "51–100 of 120 routes", 50, true, true},
		{"?page=3", "/r/100", "/r/119", "101–120 of 120 routes", 20, false, true},
		{"?page=2&sort=route&dir=desc", "/r/069", "/r/020", "51–100 of 120 routes", 50, true, true},
		{"?page=4", "/r/000", "/r/049", "1–50 of 120 routes", 50, true, false}, // past the last page
		{"?page=99999999999999999999", "/r/000", "/r/049", "1–50 of 120 routes", 50, true, false},
		{"?page=-1", "/r/000", "/r/049", "1–50 of 120 routes", 50, true, false},
		{"?page=x", "/r/000", "/r/049", "1–50 of 120 routes", 50, true, false},
	} {
		body := a.Get("/requests" + tc.query).Body
		if n := strings.Count(body, `title="/r/`); n != tc.rows {
			t.Errorf("%q lists %d routes, want %d", tc.query, n, tc.rows)
		}
		for _, want := range []string{tc.first, tc.last} {
			if !contains(body, `title="`+want+`"`) {
				t.Errorf("%q is missing %s", tc.query, want)
			}
		}
		if !contains(body, tc.shown) || contains(body, next) != tc.next || contains(body, prev) != tc.prev {
			t.Errorf("%q should say %q, next %v, previous %v", tc.query, tc.shown, tc.next, tc.prev)
		}
	}

	// The pages keep the search, order and range; changing those starts over.
	body := a.Get("/requests?page=2&q=%2Fr%2F&range=7d&sort=route").Body
	for _, want := range []string{
		`href="/requests?page=3&amp;q=%2Fr%2F&amp;range=7d&amp;sort=route"`,
		`href="/requests?q=%2Fr%2F&amp;range=7d&amp;sort=route"`,
		`href="/requests?dir=desc&amp;q=%2Fr%2F&amp;range=7d&amp;sort=route"`,
		`href="/requests?q=%2Fr%2F&amp;range=24h&amp;sort=route"`,
	} {
		if !contains(body, want) {
			t.Errorf("page 2 is missing %s", want)
		}
	}
	if contains(body, `name="page"`) {
		t.Error("a new search should start on the first page")
	}
	if body := a.Get("/requests?q=%2Fr%2F00").Body; contains(body, next) || contains(body, "of 10 routes") {
		t.Error("a table that fits on one page needs no pager")
	}
}
