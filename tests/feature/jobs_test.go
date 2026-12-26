package feature

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func jobRunItem(job, kind, queue, outcome string, attempt int, ms int64) map[string]any {
	return map[string]any{
		"id": testutil.NewEventID(), "uuid": testutil.NewEventID(), "attempt": attempt, "max_tries": 4,
		"job": job, "kind": kind, "queue": queue, "connection": "database", "outcome": outcome,
		"duration_ms": ms, "wait_ms": 250, "started_at": time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano),
	}
}

func jobsBatch(items ...map[string]any) map[string]any {
	b := telemetryBatch("production", nil, nil, nil)
	b["jobs"] = items
	return b
}

// runResults returns just the recent-runs section.
func runResults(body string) string {
	if i := strings.Index(body, `id="run-results"`); i >= 0 {
		return body[i:]
	}
	return ""
}

// tableResults returns the page from its sortable table on.
func tableResults(body string) string {
	_, table, _ := strings.Cut(body, `id="table-results"`)
	return table
}

func TestJobsPageBeforeAnyRuns(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	body := a.Get("/jobs").Body
	for _, want := range []string{"<h1>Jobs</h1>", "See every queue job your app runs", "FAULTBOX_JOB_RUNS_ENABLED", `href="/queue-failures/jobs"`, `href="/jobs" aria-current="page"`} {
		if !contains(body, want) {
			t.Errorf("empty Jobs page is missing %q", want)
		}
	}
	// No invented numbers before job runs arrive.
	for _, unwanted := range []string{"metric-chart-value", "Queue wait", "Recent attempts", "table-results"} {
		if contains(body, unwanted) {
			t.Errorf("empty Jobs page shows %q", unwanted)
		}
	}
}

func TestJobRunsAppearOnTheJobsPage(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	// The terminal failure Faultbox already tracks: ProcessPodcast, job 51, attempt 4.
	a.PostEvent(queuePath, key, testutil.Stamp(testutil.Fixture(t, "max_attempts")))
	a.WaitProcessed()

	failed := jobRunItem(`App\Jobs\ProcessPodcast`, "job", "media", "failed", 4, 1800)
	failed["job_id"] = "51"
	b := jobsBatch(
		jobRunItem(`App\Jobs\ProcessPodcast`, "job", "media", "succeeded", 1, 900),
		jobRunItem(`App\Jobs\ProcessPodcast`, "job", "media", "succeeded", 1, 1100),
		jobRunItem(`App\Jobs\ProcessPodcast`, "job", "media", "released", 3, 1500),
		failed,
		jobRunItem(`App\Notifications\InvoicePaid`, "notification", "mail", "succeeded", 1, 30),
		jobRunItem(`App\Mail\Receipt`, "mail", "mail", "succeeded", 1, 20),
	)
	resp := a.Post(telemetryPath, key, testutil.MustJSON(t, b))
	if resp.StatusCode != http.StatusAccepted || !contains(resp.Body, `"count":6`) {
		t.Fatalf("accept: %d %s", resp.StatusCode, resp.Body)
	}
	if again := a.Post(telemetryPath, key, testutil.MustJSON(t, b)); !contains(again.Body, `"status":"duplicate"`) {
		t.Fatalf("retry: %s", again.Body)
	}
	a.LoginAdmin()

	const swap = `hx-target="#job-tables" hx-select="#job-tables" hx-select-oob="#range-nav" hx-swap="outerHTML" hx-push-url="true"`
	body := a.Get("/jobs").Body
	for _, want := range []string{
		`<strong class="metric-chart-value">6</strong>`, "66.7%", `title="1 failed, 0 timed out"`, // 4 of 6 succeeded, counted once despite the retry
		"Succeeded: 4 · Retried: 1 · Failed: 1", "Queue wait", "Up to 250 ms", "Average: 250 ms · p95: 250 ms", "ProcessPodcast", "InvoicePaid", "notification", "Receipt",
		// The per-class table is the default tab.
		`<a id="tab-jobs" href="/jobs#job-tables" hx-get="/jobs" ` + swap + ` aria-current="true">Jobs</a>`, `<a id="tab-runs" href="/jobs?view=runs#job-tables" hx-get="/jobs?view=runs" ` + swap + `>Attempts</a>`,
		">3 jobs</span>", `aria-sort="descending" title="Failed or timed out"><a id="sort-failing"`,
	} {
		if !contains(body, want) {
			t.Errorf("Jobs page is missing %q", want)
		}
	}
	if strings.Index(body, "ProcessPodcast") > strings.Index(body, "InvoicePaid") {
		t.Error("the failing job should come first")
	}
	if contains(body, `id="run-results"`) || contains(body, `name="outcome"`) {
		t.Error("the attempts list and its filters belong to the Attempts tab only")
	}
	// A job in the table opens the Attempts tab filtered to it.
	if want := `href="/jobs?job=App%5CJobs%5CProcessPodcast&amp;queue=media&amp;view=runs#job-tables"`; !contains(body, want) {
		t.Errorf("job rows should link to their attempts: want %s", want)
	}

	// Links and the search keep the state they don't change; attempts have no order.
	sorted := a.Get("/jobs?range=7d&q=mail&sort=p95&dir=asc").Body
	for _, want := range []string{
		">2 jobs</span>", `aria-sort="ascending" title="Approximate"><a id="sort-p95"`,
		`href="/jobs?q=mail&amp;range=7d&amp;sort=p95"`, `href="/jobs?q=mail&amp;range=7d&amp;sort=job"`, `href="/jobs?dir=asc&amp;q=mail&amp;range=14d&amp;sort=p95"`,
		`<input type="hidden" name="sort" value="p95">`, `<input type="hidden" name="dir" value="asc">`, `href="/jobs?range=7d&amp;view=runs#job-tables"`,
	} {
		if !contains(sorted, want) {
			t.Errorf("the sorted table is missing %q", want)
		}
	}
	if none := a.Get("/jobs?q=%3Cb%3E").Body; !contains(none, "Nothing matches “&lt;b&gt;”") || !contains(none, ">0 jobs</span>") {
		t.Error("a search without results should say so, escaped")
	}

	attempts := a.Get("/jobs?view=runs").Body
	for _, want := range []string{
		swap + ` aria-current="true">Attempts</a>`, swap + `>Jobs</a>`,
		"Successful runs are kept for 48 hours", `<option value="failed" >Failed</option>`, `<input type="hidden" name="view" value="runs">`,
	} {
		if !contains(attempts, want) {
			t.Errorf("Attempts tab is missing %q", want)
		}
	}
	// The filters sit in the tabs' row, and choosing one updates them too.
	if nav, form, table := strings.Index(attempts, `id="runs-nav"`), strings.Index(attempts, `aria-label="Filter attempts" hx-get="/jobs" `+swap), strings.Index(attempts, `id="run-results"`); form < nav || form > table {
		t.Error("the filters should be between the tabs and the attempts")
	}
	failedOnly := a.Get("/jobs?view=runs&outcome=failed").Body
	if !contains(failedOnly, `<option value="failed" selected>Failed</option>`) || !contains(failedOnly, "Clear filters") || contains(attempts, "Clear filters") {
		t.Error("a chosen result should show, and can be cleared")
	}
	if contains(attempts, `id="table-results"`) {
		t.Error("the per-class table belongs to the By job tab only")
	}
	// The charts stay above every tab. Clicking a tab replaces only what is
	// below them, and the range links, which then keep that tab.
	for _, view := range []string{"jobs", "runs", "queues", "workers"} {
		page := a.Get("/jobs?range=7d&view=" + view).Body
		charts, tabs := strings.Index(page, `aria-label="Job metrics"`), strings.Index(page, `id="job-tables"`)
		if charts < 0 || charts > tabs || !contains(page, "66.7%") || !contains(page, `id="tab-jobs" href="/jobs?range=7d#job-tables"`) {
			t.Errorf("%s: the charts should be above the tabs, which keep the range", view)
		}
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, a.Server.URL+"/jobs?range=7d&view="+view, nil)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", "job-tables")
		part := testutil.Do(t, a.Client, req).Body
		if contains(part, "metric-chart") || contains(part, "<html") || !contains(part, `id="job-tables"`) || !contains(part, `id="range-nav"`) {
			t.Errorf("%s: a tab click should replace the tables, not the charts", view)
		}
		if view != "jobs" && !contains(part, `href="/jobs?range=14d&amp;view=`+view+`"`) {
			t.Errorf("%s: the range links should keep the tab", view)
		}
	}
	results := runResults(attempts)
	if m := regexp.MustCompile(`href="/queue-failures/(\d+)">Failed job</a> · <a href="/issues/(\d+)">Issue</a>`).FindStringSubmatch(results); m == nil {
		t.Error("the failed run should link to its failed job and issue")
	}
	if !contains(results, `href="/app-notifications" title="Open Notifications">notification</a>`) || !contains(results, `href="/mail" title="Open Mail">mail</a>`) {
		t.Error("queued notifications and mail should link to their pages")
	}

	// Filters work through GET parameters.
	onlyFailed := runResults(a.Get("/jobs?outcome=failed").Body)
	if strings.Count(onlyFailed, "<tr>") != 2 || !contains(onlyFailed, "Failed</span>") { // header row + one run
		t.Errorf("outcome filter: %s", onlyFailed)
	}
	byKind := runResults(a.Get("/jobs?kind=notification").Body)
	if !contains(byKind, "InvoicePaid") || contains(byKind, "ProcessPodcast") {
		t.Error("kind filter should show only the notification")
	}
	byJob := runResults(a.Get("/jobs?queue=media&job=" + url.QueryEscape(`App\Jobs\ProcessPodcast`)).Body)
	if strings.Count(byJob, "<tr>") != 5 || contains(byJob, "InvoicePaid") {
		t.Error("job and queue filters should show the four ProcessPodcast runs")
	}
	none := runResults(a.Get("/jobs?since=1h&job=" + url.QueryEscape(`App\Jobs\Missing`)).Body)
	if !contains(none, "No matching runs") || !contains(none, "Clear filters") {
		t.Error("a filter with no runs should say so and offer to clear it")
	}
	// Unknown values are ignored rather than matching nothing.
	if junk := runResults(a.Get("/jobs?view=runs&outcome=bogus&kind=cron&since=forever").Body); strings.Count(junk, "<tr>") != 7 {
		t.Error("unknown filter values should be ignored")
	}
	// Only invalid filters, and no tab chosen: the default tab.
	if junk := a.Get("/jobs?outcome=bogus").Body; !contains(junk, `id="table-results"`) {
		t.Error("invalid filters alone shouldn't switch tabs")
	}
	if bad := a.Get("/jobs?view=elsewhere").Body; !contains(bad, `id="table-results"`) {
		t.Error("an unknown view falls back to the By job tab")
	}

	// HTMX filter changes get only the results.
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, a.Server.URL+"/jobs?outcome=released", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "run-results")
	frag := testutil.Do(t, a.Client, req).Body
	if !strings.HasPrefix(strings.TrimSpace(frag), `<section id="run-results"`) || contains(frag, "<h1>") {
		t.Errorf("HTMX should get the results fragment only, got %.200s", frag)
	}
}

func TestJobRunsAreValidatedAtTheAPI(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	bad := jobRunItem("send mail to jane@example.com", "job", "default", "finished", 1, -5)
	resp := a.Post(telemetryPath, key, testutil.MustJSON(t, jobsBatch(bad)))
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d %s", resp.StatusCode, resp.Body)
	}
	for _, want := range []string{"jobs[0].job", "jobs[0].outcome", "jobs[0].duration_ms"} {
		if !contains(resp.Body, want) {
			t.Errorf("validation errors should mention %s: %s", want, resp.Body)
		}
	}
	if contains(resp.Body, "jane@example.com") {
		t.Error("the rejected value must not be echoed back")
	}
}

func TestOlderSuccessfulRunsExplainedInEmptyList(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	p, _ := testutil.NewProjectKey(t, a.Store(), "Shop")
	// Only a failed run is listed; the empty filtered list explains the window.
	if _, _, err := a.Store().IngestTelemetry(t.Context(), p.ID, store.TelemetryBatch{BatchID: testutil.NewEventID(), Jobs: []store.NewJobRun{{
		UUID: testutil.NewEventID(), Attempt: 1, Environment: "production", JobName: `App\Jobs\A`, Kind: "job",
		Outcome: store.JobFailed, DurationMs: 5, StartedAt: time.Now().Add(-time.Hour),
	}}}); err != nil {
		t.Fatal(err)
	}
	a.LoginAdmin()
	body := runResults(a.Get("/jobs?outcome=succeeded").Body)
	if !contains(body, "Successful runs older than 48 hours aren't kept") {
		t.Errorf("empty list should explain retention: %.400s", body)
	}
}
