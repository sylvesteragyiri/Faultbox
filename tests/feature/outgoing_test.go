package feature

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func outgoingPayload(host string) map[string]any {
	at := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	return map[string]any{
		"batch_id": testutil.NewEventID(), "environment": "production",
		"outgoing": []any{map[string]any{
			"timestamp": at, "host": host, "ok": 3, "client_error": 0, "rate_limited": 0, "server_error": 1, "timed_out": 0,
			"connection_failed": 0, "total_ms": 2100, "max_ms": 1800, "buckets": []int{0, 0, 0, 3, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0},
		}},
		"outgoing_samples": []any{map[string]any{
			"timestamp": at, "method": "POST", "host": host, "path": "/v1/charges/*", "status": 503,
			"outcome": "server_error", "duration_ms": 1800, "correlation_id": "req-42",
		}},
	}
}

func TestOutgoingCallsAreAcceptedAndValidated(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")

	body := testutil.MustJSON(t, outgoingPayload("api.example.com"))
	if resp := a.Post(telemetryPath, key, body); resp.StatusCode != http.StatusAccepted || !contains(resp.Body, `"status":"accepted","count":2`) {
		t.Fatalf("accept: %d %s", resp.StatusCode, resp.Body)
	}
	if resp := a.Post(telemetryPath, key, body); !contains(resp.Body, `"status":"duplicate"`) {
		t.Fatalf("retry: %s", resp.Body)
	}
	resp := a.Post(telemetryPath, key, testutil.MustJSON(t, outgoingPayload("user:hunter2@api.example.com")))
	if resp.StatusCode != http.StatusUnprocessableEntity || !contains(resp.Body, "outgoing[0].host") || contains(resp.Body, "hunter2") {
		t.Fatalf("credentials in a host: %d %s", resp.StatusCode, resp.Body)
	}
}

func TestTelemetryHasItsOwnRateLimit(t *testing.T) {
	t.Parallel()
	cfg := testutil.Config(t)
	cfg.RateLimit, cfg.RateBurst = 1, 2
	a := testutil.NewAppWithConfig(t, cfg)
	_, key := testutil.NewProjectKey(t, a.Store(), "Noisy")

	limited := false
	for range 10 {
		resp := a.Post(telemetryPath, key, testutil.MustJSON(t, outgoingPayload("api.example.com")))
		if resp.StatusCode == http.StatusTooManyRequests {
			limited = resp.Header.Get("Retry-After") != ""
			break
		}
	}
	if !limited {
		t.Fatal("telemetry should be rate limited, with a Retry-After")
	}
	// A project that used up its telemetry allowance can still report errors.
	a.PostEvent(eventsPath, key, testutil.Stamp(testutil.Fixture(t, "model_not_found")))
}

// sendOutgoing posts a batch through the API.
func sendOutgoing(t *testing.T, a *testutil.App, key string, payload map[string]any) {
	t.Helper()
	if resp := a.Post(telemetryPath, key, testutil.MustJSON(t, payload)); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("send outgoing calls: %d %s", resp.StatusCode, resp.Body)
	}
}

func TestOutgoingPageBeforeAnyCalls(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	if resp := a.Get("/outgoing"); contains(resp.Body, "Outgoing") {
		t.Error("the page should need a login")
	}
	a.LoginAdmin()
	body := a.Get("/outgoing").Body
	for _, want := range []string{"<h1>Outgoing</h1>", "Nothing yet", "Not covered:", "Stripe", "FAULTBOX_OUTGOING_ENABLED", `href="/outgoing" aria-current="page"`} {
		if !contains(body, want) {
			t.Errorf("empty page is missing %q", want)
		}
	}
	// No invented numbers before calls arrive.
	for _, unwanted := range []string{"Failure rate", "metric-chart-card", "row-table", "range-nav"} {
		if contains(body, unwanted) {
			t.Errorf("empty page shows %q", unwanted)
		}
	}
	if body := a.Get("/outgoing?range=1h").Body; !contains(body, "No calls in the last hour") || !contains(body, `href="/outgoing">Show the last 30 days`) {
		t.Error("an empty short range should offer the longest one")
	}
	if resp := a.Get("/outgoing/api.example.com"); resp.StatusCode != http.StatusOK || !contains(resp.Body, "No calls to this host in the last 30 days") {
		t.Errorf("unknown host: %d", resp.StatusCode)
	}
	if resp := a.Get("/outgoing/" + strings.Repeat("a", 300)); resp.StatusCode != http.StatusNotFound {
		t.Errorf("overlong host: %d", resp.StatusCode)
	}
}

func TestOutgoingCallsAppearOnTheirPages(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	shop, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	billing, billingKey := testutil.NewProjectKey(t, a.Store(), "Billing")
	sendOutgoing(t, a, key, outgoingPayload("api.example.com")) // 4 calls, 1 failed
	sendOutgoing(t, a, key, outgoingPayload("erp.internal:8443"))
	sendOutgoing(t, a, billingKey, outgoingPayload("rates.example.com"))
	// An error from the same request as the failed sample.
	event := testutil.Stamp(testutil.Fixture(t, "model_not_found"))
	event["correlation_id"] = "req-42"
	a.PostEvent(eventsPath, key, event)
	a.WaitProcessed()
	a.LoginAdmin()

	for _, rg := range []string{"", "?range=1h", "?range=24h", "?range=7d", "?range=nonsense"} {
		body := a.Get("/outgoing" + rg).Body
		for _, want := range []string{"api.example.com", "erp.internal:8443", "rates.example.com", "25%", `<strong class="metric-chart-value">12</strong>`, "3 hosts"} {
			if !contains(body, want) {
				t.Errorf("/outgoing%s is missing %q", rg, want)
			}
		}
	}
	body := a.Get("/outgoing?range=1h").Body
	if !contains(body, "Outgoing calls per 5 minutes, last hour") || !contains(body, `href="/outgoing/erp.internal:8443?range=1h"`) {
		t.Error("the hour should chart 5-minute steps and keep its range in host links")
	}
	if body := a.Get("/outgoing?q=RATES").Body; contains(body, "erp.internal") || !contains(body, "rates.example.com") {
		t.Error("the search should narrow the host table")
	}
	// A heading sorts the table and keeps the range and the search.
	body = a.Get("/outgoing?range=1h&q=example&sort=host").Body
	if strings.Index(body, `title="api.example.com"`) > strings.Index(body, `title="rates.example.com"`) || !contains(body, "2 hosts") {
		t.Error("sorted by host, api should come before rates")
	}
	if !contains(body, `aria-sort="ascending"`) || !contains(body, `/outgoing?dir=desc&amp;q=example&amp;range=1h&amp;sort=host`) {
		t.Error("the sorted heading should say so and link to the reverse")
	}
	if body := a.Get("/outgoing?q=%3Cscript%3E").Body; !contains(body, "Nothing matches") || contains(body, "<script>”") {
		t.Error("an unmatched search should say so, escaped")
	}

	// One host: its totals, its sample and the issue from the same request.
	body = a.Get("/outgoing/api.example.com").Body
	for _, want := range []string{"api.example.com</h1>", "Slow and failed calls", "Timeouts", "Unreachable", "POST /v1/charges/*", "503 Server error", "1.8 s", "req-42", "Issue from the same request"} {
		if !contains(body, want) {
			t.Errorf("host page is missing %q", want)
		}
	}
	if contains(body, "erp.internal") || contains(body, "rates.example.com") {
		t.Error("the host page shows other hosts")
	}
	issues, err := a.Store().ListIssues(context.Background(), store.IssueFilter{})
	if err != nil || len(issues.Issues) != 1 || !contains(body, `href="/issues/`+strconv.FormatInt(issues.Issues[0].ID, 10)+`"`) {
		t.Errorf("the sample should link to the issue: %v", err)
	}

	// Filters, as a page and as the fragment HTMX swaps in.
	if body := a.Get("/outgoing/api.example.com?kind=slow").Body; !contains(body, "No matching calls") || contains(body, "/v1/charges") {
		t.Error("the failed call isn't a slow one")
	}
	if body := a.Get("/outgoing/api.example.com?kind=failed&outcome=server_error").Body; !contains(body, "/v1/charges/*") {
		t.Error("the failed call should match its own outcome")
	}
	if body := a.Get("/outgoing/api.example.com?kind=bogus&outcome=bogus&page=-3").Body; !contains(body, "/v1/charges/*") {
		t.Error("unknown filters should be ignored")
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, a.Server.URL+"/outgoing/api.example.com?kind=failed", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "sample-results")
	if frag := testutil.Do(t, a.Client, req).Body; contains(frag, "<html") || !contains(frag, `id="sample-results"`) {
		t.Error("a filter change should return only the results")
	}

	// The project switcher applies to both pages.
	a.PostForm("/scope", url.Values{"project": {strconv.FormatInt(billing.ID, 10)}, "next": {"/outgoing"}}, a.CSRF("/outgoing"))
	if body := a.Get("/outgoing").Body; contains(body, "erp.internal") || !contains(body, "rates.example.com") || !contains(body, "in Billing") {
		t.Error("the page should follow the selected project")
	}
	if body := a.Get("/outgoing/api.example.com").Body; !contains(body, "No calls to this host") || contains(body, "/v1/charges") {
		t.Errorf("the host page should follow the selected project (%s)", shop.Name)
	}
}

func TestHostAlertSettings(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()

	// Off unless someone turns them on.
	path, _ := createWebhook(t, a, "Ops", "https://hooks.example.com/ops", nil)
	if c := onlyChannel(t, a); c.WatchesOutgoing() || c.OutgoingMinCalls != store.DefaultOutgoingMinCalls {
		t.Fatalf("new channel = %+v", c)
	}
	if body := a.Get("/notifications").Body; contains(body, "host failing") {
		t.Error("host alerts are off, so the channel list shouldn't mention them")
	}

	form := url.Values{
		"name": {"Ops"}, "enabled": {"1"}, "url": {"https://hooks.example.com/ops"}, "cooldown": {"30"},
		"outgoing_failure_percent": {"25"}, "outgoing_p95_ms": {"2500"}, "outgoing_min_calls": {"10"},
	}
	a.PostForm(path, form, a.CSRF(path))
	if c := onlyChannel(t, a); c.OutgoingFailurePercent != 25 || c.OutgoingP95Ms != 2500 || c.OutgoingMinCalls != 10 || c.OnNewIssue {
		t.Fatalf("saved channel = %+v", c)
	}
	if body := a.Get(path).Body; !contains(body, `name="outgoing_failure_percent" value="25"`) || !contains(body, `<option value="2500" selected>2.5 s</option>`) {
		t.Error("the form should show the saved limits")
	}
	if body := a.Get("/notifications").Body; !contains(html.UnescapeString(body), "Host failing 25%+") || !contains(body, "host p95 over 2.5 s") {
		t.Error("the channel list should name the host alerts")
	}

	form.Set("outgoing_failure_percent", "250")
	if page := a.PostForm(path, form, a.CSRF(path)); page.StatusCode != http.StatusUnprocessableEntity || !contains(page.Body, "between 0 (off) and 100 percent") {
		t.Errorf("an impossible rate: %d", page.StatusCode)
	}
	form.Set("outgoing_failure_percent", "lots")
	if page := a.PostForm(path, form, a.CSRF(path)); !contains(page.Body, "must be a whole number") {
		t.Error("text isn't a rate")
	}
	if c := onlyChannel(t, a); c.OutgoingFailurePercent != 25 {
		t.Error("a rejected form shouldn't change the channel")
	}
}

func onlyChannel(t *testing.T, a *testutil.App) store.Channel {
	t.Helper()
	channels, err := a.Store().Channels(context.Background())
	if err != nil || len(channels) != 1 {
		t.Fatalf("channels = %v, %v", channels, err)
	}
	return channels[0]
}
