package feature

import (
	"net/http"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

const breakdownRunID = "0192f3a4-5b6c-7d8e-9f01-0000000000aa"

// breakdownPayload is one example request and one failed job run that say
// where their time went, and a slow call and query of each.
func breakdownPayload(route string) map[string]any {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	p := requestsPayload("GET", route)
	sample := p["request_samples"].([]any)[0].(map[string]any)
	sample["duration_ms"] = 3000
	sample["breakdown"] = map[string]any{
		"action": `App\Http\Controllers\InvoiceController@show`, "queries": 14, "query_us": 200_000, "calls": 1, "call_us": 1_900_000,
		"parts": []any{
			map[string]any{"kind": "query", "connection": "mysql", "sql": "select * from `lines` where `id` = ?", "times": 12, "us": 180_000, "start_us": 1_950_000, "origin": "app/Http/Controllers/InvoiceController.php:42"},
			map[string]any{"kind": "call", "method": "GET", "host": "api.xero.com", "path": "/v1/invoices/*", "times": 1, "us": 1_900_000, "start_us": 0, "failed": 1, "origin": "app/Services/XeroService.php:88"},
		},
	}
	p["jobs"] = []any{map[string]any{
		"id": breakdownRunID, "attempt": 2, "max_tries": 3, "job": `App\Jobs\SyncInvoice`, "kind": "job", "queue": "default", "connection": "redis",
		"outcome": "failed", "duration_ms": 2000, "started_at": now, "breakdown": map[string]any{"calls": 0, "call_us": 0, "parts": []any{}},
	}}
	call := func(id string) map[string]any {
		return map[string]any{"timestamp": now, "method": "GET", "host": "api.xero.com", "path": "/v1/invoices/*", "status": 200, "outcome": "ok",
			"duration_ms": 1900, "origin": "app/Services/XeroService.php:88", "correlation_id": id}
	}
	p["outgoing"] = []any{map[string]any{"timestamp": now, "host": "api.xero.com", "ok": 2, "total_ms": 3800, "max_ms": 1900,
		"buckets": []int{0, 0, 0, 0, 0, 0, 0, 2, 0, 0, 0, 0, 0, 0}}}
	p["outgoing_samples"] = []any{call("req-42"), call(breakdownRunID)}
	return p
}

func TestWhereTheTimeWent(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	if resp := a.Post(telemetryPath, key, testutil.MustJSON(t, breakdownPayload("/invoices/{id}"))); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("%d %s", resp.StatusCode, resp.Body)
	}
	if resp := a.Post(telemetryPath, key, testutil.MustJSON(t, requestsPayload("GET", "/old-sdk"))); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("%d %s", resp.StatusCode, resp.Body)
	}
	unordered := breakdownPayload("/no-starts") // an SDK that doesn't send when steps started
	delete(unordered, "jobs")
	delete(unordered, "outgoing")
	delete(unordered, "outgoing_samples")
	sample := unordered["request_samples"].([]any)[0].(map[string]any)
	sample["correlation_id"] = "req-43"
	for _, part := range sample["breakdown"].(map[string]any)["parts"].([]any) {
		delete(part.(map[string]any), "start_us")
	}
	if resp := a.Post(telemetryPath, key, testutil.MustJSON(t, unordered)); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("%d %s", resp.StatusCode, resp.Body)
	}
	a.Get("/requests/examples/1") // needs a login
	a.LoginAdmin()

	has := func(path string, want ...string) string {
		t.Helper()
		resp := a.Get(path)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
		for _, w := range want {
			if !contains(resp.Body, w) {
				t.Errorf("%s lacks %q", path, w)
			}
		}
		return resp.Body
	}
	has("/requests/examples/1", "GET /invoices/{id}", "InvoiceController::show", "Database</dt>", "14 queries", "200 ms", "app/Http/Controllers/InvoiceController.php:42",
		"12 times", "2 more queries", "Calls to other services</dt>", "1 call<", "api.xero.com/v1/invoices/*", "app/Services/XeroService.php:88", "1.9 s", "The app's own code", "900 ms", "3 s",
		`href="/outgoing/api.xero.com"`, `<rect class="split-call" x="0%"`, `<rect class="split-query" x="63.3%"`, `<rect class="split-own" x="70%"`, "in the order they first ran")
	if older := has("/requests/examples/3", `<rect class="split-query" x="0%"`, "isn't the order they ran in"); contains(older, "in the order they first ran") {
		t.Error("an order that isn't known")
	}
	// An older SDK: said, instead of zeros.
	if old := has("/requests/examples/2", "GET /old-sdk", "No breakdown for this request", "SDK may be too old"); contains(old, "Database") {
		t.Error("zeros for a request without a breakdown")
	}
	// Queries aren't monitored there: said too.
	if run := has("/jobs/runs/1", "SyncInvoice", "Failed", "2 of 3", "not monitored", ">none<", "Everything else", "2 s"); contains(run, "own code</dt>") {
		t.Error("what is left isn't only the app's own code")
	}

	has(routeURL("GET", "/invoices/{id}"), `href="/requests/examples/1"`)
	has("/jobs?view=runs", `href="/jobs/runs/1"`)
	has("/outgoing/api.xero.com", `href="/requests/examples/1"`, `href="/jobs/runs/1"`, "app/Services/XeroService.php:88")

	for _, path := range []string{"/requests/examples/99", "/requests/examples/0", "/requests/examples/x", "/jobs/runs/99", "/jobs/runs/-1"} {
		if resp := a.Get(path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}
}
