package feature

import (
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func octanePayload(worker, request string) map[string]any {
	now := time.Now().UTC()
	at := now.Format(time.RFC3339Nano)
	started := now.Add(-45 * time.Second).Format(time.RFC3339Nano)
	return map[string]any{
		"batch_id": testutil.NewEventID(), "environment": "production",
		"octane": map[string]any{
			"workers": []any{
				map[string]any{"id": worker, "host": "web-1", "state": "busy", "started_at": started, "active_at": started, "requests": 812, "streams": 3, "memory": 48 << 20},
				map[string]any{"id": testutil.NewEventID(), "host": "web-1", "state": "crashed", "reason": "memory_limit", "started_at": started, "active_at": at, "requests": 5, "memory": 60 << 20},
			},
			"samples":    []any{map[string]any{"worker_id": worker, "timestamp": at, "memory": 48 << 20, "requests": 812}},
			"requests":   []any{map[string]any{"id": request, "worker_id": worker, "host": "web-1", "method": "GET", "route": "/feed/{channel}", "user_id": "42", "stream": true, "stuck": true, "end": "running", "started_at": started, "duration_ms": 45000}},
			"saturation": []any{map[string]any{"host": "web-1", "timestamp": at, "busy": 1, "total": 1}},
		},
	}
}

func TestOctanePageBeforeAnyWorkers(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	if resp := a.Get("/octane"); contains(resp.Body, "Octane") {
		t.Error("the page should need a login")
	}
	a.LoginAdmin()
	body := a.Get("/octane").Body
	for _, want := range []string{"<h1>Octane</h1>", "Nothing yet", "faultbox:flush", "FAULTBOX_OCTANE_STORE", "aren't supported yet", `href="/octane" aria-current="page"`} {
		if !contains(body, want) {
			t.Errorf("empty page is missing %q", want)
		}
	}
	for _, unwanted := range []string{"metric-chart-card", "range-nav", "row-table"} {
		if contains(body, unwanted) {
			t.Errorf("empty page shows %q", unwanted)
		}
	}
}

func TestOctaneReportsAppearOnThePage(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	payload := octanePayload(testutil.NewEventID(), testutil.NewEventID())
	body := testutil.MustJSON(t, payload)
	if resp := a.Post(telemetryPath, key, body); resp.StatusCode != http.StatusAccepted || !contains(resp.Body, `"status":"accepted","count":5`) {
		t.Fatalf("accept: %d %s", resp.StatusCode, resp.Body)
	}
	if resp := a.Post(telemetryPath, key, body); !contains(resp.Body, `"status":"duplicate"`) {
		t.Fatalf("retry: %s", resp.Body)
	}
	a.LoginAdmin()
	page := a.Get("/octane").Body
	for _, want := range []string{"1 of 1", "Every worker is busy", "GET /feed/{channel}", "Still running", "45 s", "48.0 MiB", "Shop", "Faultbox::stream(", "1 worker running", "user 42", "1 of 1 busy on one host · every worker busy for 1 min"} {
		if !contains(page, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	for _, u := range []string{"/octane?range=7d", "/octane?range=30d", "/octane?range=nonsense", "/octane?kind=streams", "/octane?kind=nonsense"} {
		if resp := a.Get(u); resp.StatusCode != http.StatusOK || !contains(resp.Body, "/feed/{channel}") {
			t.Errorf("%s: %d", u, resp.StatusCode)
		}
	}
	for _, u := range []string{"/octane?kind=requests", "/octane?kind=crashed"} {
		if !contains(a.Get(u).Body, "None in the last 24 hours") {
			t.Errorf("%s should list nothing", u)
		}
	}
	if !contains(a.Get("/octane?range=7d").Body, `href="/octane?kind=streams&amp;range=7d#runs"`) {
		t.Error("the filter should keep the range")
	}
	sorted := a.Get("/octane?sort=memory&kind=streams").Body
	if !contains(sorted, `aria-sort="descending"`) || !contains(sorted, `/octane?dir=asc&amp;kind=streams&amp;sort=memory`) || !contains(sorted, `href="/octane?kind=streams&amp;range=7d&amp;sort=memory"`) {
		t.Error("the workers should sort by memory, and links keep the order")
	}
}

func TestOctaneReportsAreValidated(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	payload := octanePayload(testutil.NewEventID(), testutil.NewEventID())
	payload["octane"].(map[string]any)["requests"].([]any)[0].(map[string]any)["route"] = "/feed?token=hunter2"
	resp := a.Post(telemetryPath, key, testutil.MustJSON(t, payload))
	if resp.StatusCode != http.StatusUnprocessableEntity || !contains(resp.Body, "octane.requests[0].route") || contains(resp.Body, "hunter2") {
		t.Fatalf("query string in a route: %d %s", resp.StatusCode, resp.Body)
	}
	payload["octane"] = map[string]any{}
	if resp := a.Post(telemetryPath, key, testutil.MustJSON(t, payload)); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("empty report: %d", resp.StatusCode)
	}
}

func TestOctaneAlertSettings(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	if body := a.Get("/notifications/channels/new?kind=webhook").Body; !contains(body, `name="octane_stuck" value="1" checked`) || !contains(body, `name="octane_crashes" value="5"`) {
		t.Error("a new channel should offer Octane alerts, turned on")
	}
	form := url.Values{"kind": {"webhook"}, "name": {"Ops"}, "url": {"https://hooks.example.com/x"}, "enabled": {"1"}, "cooldown": {"30"},
		"octane_leak": {"1"}, "octane_crashes": {"7"}}
	if resp := a.PostForm("/notifications/channels", form, a.CSRF("/notifications/channels/new?kind=webhook")); resp.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	body := a.Get("/notifications/channels/1").Body
	if !contains(body, `name="octane_leak" value="1" checked`) || contains(body, `name="octane_stuck" value="1" checked`) || !contains(body, `name="octane_crashes" value="7"`) {
		t.Error("the settings should be saved")
	}
	form.Set("octane_crashes", "many")
	if resp := a.PostForm("/notifications/channels/1", form, a.CSRF("/notifications/channels/1")); !contains(resp.Body, "must be a whole number") {
		t.Error("an invalid number should be refused")
	}
}

func TestOctanePageIsFast(t *testing.T) {
	if testing.Short() {
		t.Skip("seeds two days of samples")
	}
	a := testutil.NewApp(t)
	p, _ := testutil.NewProjectKey(t, a.Store(), "Shop")
	if err := testutil.SeedOctane(t.Context(), a.Store(), p.ID, 32, 48*time.Hour, 30); err != nil {
		t.Fatal(err)
	}
	a.LoginAdmin()
	for _, u := range []string{"/octane", "/octane?range=30d"} {
		var took []time.Duration
		for range 20 {
			start := time.Now()
			if resp := a.Get(u); !contains(resp.Body, "32 workers running") {
				t.Fatalf("%s: no workers", u)
			}
			took = append(took, time.Since(start))
		}
		sort.Slice(took, func(i, j int) bool { return took[i] < took[j] })
		t.Logf("%s: median %s, p95 %s", strings.TrimPrefix(u, "/"), took[10], took[18])
		if took[18] > 300*time.Millisecond {
			t.Errorf("%s: p95 %s, over 300 ms", u, took[18])
		}
	}
}
