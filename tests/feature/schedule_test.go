package feature

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func scheduledItem(key int, kind, name, description, expression string, next time.Duration) map[string]any {
	return map[string]any{"key": fmt.Sprintf("%032x", key), "kind": kind, "name": name, "description": description, "expression": expression,
		"timezone": "UTC", "next_due_at": time.Now().UTC().Add(next).Format(time.RFC3339Nano)}
}

func scheduledRunItem(task map[string]any, status string, ms int64) map[string]any {
	return map[string]any{"id": testutil.NewEventID(), "task": task, "status": status, "duration_ms": ms,
		"started_at": time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)}
}

func TestScheduledTasksPageBeforeAnyRuns(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	body := a.Get("/schedule").Body
	for _, want := range []string{"<h1>Scheduled tasks</h1>", "See every task Laravel&#39;s scheduler runs", "FAULTBOX_SCHEDULE_ENABLED", `href="/schedule" aria-current="page"`} {
		if !contains(body, want) && !contains(body, strings.ReplaceAll(want, "&#39;", "'")) {
			t.Errorf("empty page is missing %q", want)
		}
	}
	for _, unwanted := range []string{"Success rate", "Late now"} {
		if contains(body, unwanted) {
			t.Errorf("empty page shows %q", unwanted)
		}
	}
	if !contains(a.Get("/jobs").Body, `<a href="/schedule">Scheduled tasks</a>`) {
		t.Error("the Jobs page should say where scheduled tasks are")
	}
}

func TestScheduledTasksAppearOnTheirPage(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	sync := scheduledItem(1, "command", "app:sync", "Sync <the> ERP", "*/5 * * * *", 4*time.Minute+30*time.Second)
	prune := scheduledItem(2, "job", `App\Jobs\PruneCarts`, "", "0 2 * * *", 5*time.Hour+time.Minute)
	closure := scheduledItem(3, "call", "Closure", "Delete expired invitations", "0 0 * * *", -3*time.Hour) // should have run
	failed := scheduledRunItem(sync, "failed", 1800)
	failed["exit_code"], failed["error"] = 3, map[string]any{"type": "RuntimeException", "message": "ERP is down"}
	skipped := scheduledRunItem(sync, "skipped", 0)
	skipped["skip_reason"] = "overlap"
	b := telemetryBatch("production", nil, nil, nil)
	b["scheduled_tasks"] = []any{sync, prune, closure}
	b["scheduled_runs"] = []any{failed, skipped, scheduledRunItem(prune, "succeeded", 90)}
	if resp := a.Post(telemetryPath, key, testutil.MustJSON(t, b)); resp.StatusCode != http.StatusAccepted || !contains(resp.Body, `"count":6`) {
		t.Fatalf("accept: %d %s", resp.StatusCode, resp.Body)
	}
	a.LoginAdmin()

	body := a.Get("/schedule").Body
	for _, want := range []string{
		"Late now", "3 tasks</strong>", `Skipped</span><strong class="metric-chart-value">1</strong>`, "50%",
		"app:sync", "Sync &lt;the&gt; ERP", "Every 5 minutes", "in 4 minutes", ">Failed</span>",
		"PruneCarts", "Dispatches a job", "Daily at 02:00 <span class=\"muted\">UTC</span>", "in 5 hours",
		"Delete expired invitations", ">Late</span>", "Due 3 hours ago", "Never",
		`href="/commands?q=app%3Async"`, `href="/jobs?job=App%5CJobs%5CPruneCarts&amp;view=runs#job-tables"`,
		`href="/schedule?task=1&amp;view=runs#schedule-tables"`,
	} {
		if !contains(body, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	if contains(body, "Every task on the schedule is late") {
		t.Error("the scheduler hasn't stopped when only one of three tasks is late")
	}
	next := body[strings.Index(body, `class="due-list"`):strings.Index(body, "</ol>")]
	for name, list := range map[string]string{"the table": body[strings.Index(body, "<tbody>"):], "what's due next": next} {
		// Late, then failing in the table and due soonest in the other.
		if late, failing, last := strings.Index(list, "Delete expired invitations"), strings.Index(list, `title="app:sync`), strings.Index(list, "PruneCarts"); late < 0 || late > failing || failing > last {
			t.Errorf("%s isn't in order: %d %d %d", name, late, failing, last)
		}
	}
	if contains(body, "aria-sort") || !contains(body, "Late tasks come first") {
		t.Error("no column orders the table until one is chosen")
	}
	if strings.Contains(body, `id="sort-"`) {
		t.Error("the Schedule column can't order the table")
	}
	if contains(body, `id="run-results"`) {
		t.Error("the runs list belongs to its own tab")
	}
	if found := a.Get("/schedule?q=prune&sort=next").Body; !contains(tableResults(found), "PruneCarts") || contains(tableResults(found), `title="app:sync`) || !contains(found, "1 task</h2>") {
		t.Error("search should narrow the table")
	}
	if none := a.Get("/schedule?q=zzz").Body; !contains(none, "Nothing matches “zzz”") {
		t.Error("a search without results should say so")
	}

	for path, want := range map[string]string{
		"/schedule?sort=next":            `aria-sort="ascending"`, // the soonest first
		"/schedule?sort=next&dir=desc":   `aria-sort="descending"`,
		"/schedule?sort=failing":         `aria-sort="descending"`,
		"/schedule?sort=failing&q=prune": `<input type="hidden" name="sort" value="failing">`,
		"/schedule?range=7d":             `href="/schedule?range=7d&amp;sort=skipped"`,
	} {
		if !contains(a.Get(path).Body, want) {
			t.Errorf("%s is missing %q", path, want)
		}
	}
	for _, path := range []string{"/schedule?sort=nope", "/schedule?sort=slowest", "/schedule?sort="} { // an old link, or nonsense
		if contains(a.Get(path).Body, "aria-sort") {
			t.Errorf("%s should order the table as it opens", path)
		}
	}

	runs := runResults(a.Get("/schedule?view=runs").Body)
	for _, want := range []string{"RuntimeException", "ERP is down", "exit 3", "The run before it was still going.", "Successful runs and skips are kept for 48 hours"} {
		if !contains(runs, want) {
			t.Errorf("runs tab is missing %q", want)
		}
	}
	for path, rows := range map[string]int{
		"/schedule?view=runs":                       3,
		"/schedule?status=failed":                   1, // a filter opens the runs tab
		"/schedule?task=2":                          1,
		"/schedule?status=succeeded&since=24h":      1,
		"/schedule?view=runs&status=x&task=-1&page": 3, // unknown values are ignored
	} {
		if got := strings.Count(runResults(a.Get(path).Body), "<tr>") - 1; got != rows {
			t.Errorf("%s lists %d runs, want %d", path, got, rows)
		}
	}
	if none := runResults(a.Get("/schedule?task=3").Body); !contains(none, "No matching runs") || !contains(none, "Clear filters") {
		t.Error("a task without runs should say so")
	}

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, a.Server.URL+"/schedule?status=failed", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "run-results")
	if frag := testutil.Do(t, a.Client, req).Body; !strings.HasPrefix(strings.TrimSpace(frag), `<section id="run-results"`) || contains(frag, "<h1>") {
		t.Errorf("HTMX should get the results fragment only, got %.200s", frag)
	}
}

// When every task is late, the page says what to check.
func TestScheduledTasksPageSaysTheSchedulerStopped(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	b := telemetryBatch("production", nil, nil, nil)
	b["scheduled_tasks"] = []any{scheduledItem(1, "command", "app:sync", "", "0 * * * *", -3*time.Hour), scheduledItem(2, "exec", "mysqldump", "", "0 * * * *", -2*time.Hour)}
	if resp := a.Post(telemetryPath, key, testutil.MustJSON(t, b)); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("accept: %d %s", resp.StatusCode, resp.Body)
	}
	a.LoginAdmin()
	body := a.Get("/schedule").Body
	for _, want := range []string{"Every task on the schedule is late", "<code>schedule:run</code>", ">shell</span>", "No runs"} {
		if !contains(body, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	if contains(body, `<strong class="metric-chart-value">0%`) || contains(body, `<strong class="metric-chart-value">100%`) {
		t.Error("no success rate without runs")
	}
}

func TestScheduledTasksAreValidatedAtTheAPI(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	b := telemetryBatch("production", nil, nil, nil)
	b["scheduled_runs"] = []any{scheduledRunItem(scheduledItem(1, "command", "app:sync --token=s3cret", "", "* * * * *", time.Minute), "succeeded", 5)}
	resp := a.Post(telemetryPath, key, testutil.MustJSON(t, b))
	if resp.StatusCode != http.StatusUnprocessableEntity || !contains(resp.Body, "scheduled_runs[0].task.name") || contains(resp.Body, "s3cret") {
		t.Errorf("a command line should be refused without echoing it: %d %s", resp.StatusCode, resp.Body)
	}
}
