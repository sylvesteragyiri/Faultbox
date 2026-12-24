package feature

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func TestDashboardProjectsHeatmapAndRange(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)

	body := a.Get("/").Body
	for _, want := range []string{
		"<h1>Dashboard</h1>", `class="row-table project-table"`, "<span>Shop</span></button>", "any environment",
		`href="/projects/1" aria-label="Settings for Shop"`,
		`class="chart heatmap"`, `class="cell"`, "Show as table", "Less", "More", // activity heatmap
		`aria-current="true">30 days`, // default range
	} {
		if !contains(body, want) {
			t.Errorf("dashboard is missing %q", want)
		}
	}
	if n := strings.Count(body, `class="cell"`); n < 7*11 || n > 7*12 {
		t.Errorf("%d heatmap days, want 12 weeks up to today", n)
	}
	if n := strings.Count(body, `class="bar"`); n != 30 {
		t.Errorf("%d day columns, want 30", n)
	}

	week := a.Get("/?range=7d").Body
	if n := strings.Count(week, `class="bar"`); n != 7 {
		t.Errorf("7-day range: %d columns, want 7", n)
	}
	for _, want := range []string{`aria-current="true">7 days`, `href="/requests?range=7d"`, `href="/jobs?range=7d"`, "in the last 7 days"} {
		if !contains(week, want) {
			t.Errorf("7-day range is missing %q", want)
		}
	}
	if bad := a.Get("/?range=banana").Body; !contains(bad, `aria-current="true">30 days`) {
		t.Error("an unknown range should fall back to 30 days")
	}
}

// Requests and jobs are only charted once an app reports them, and they
// follow the environment.
func TestDashboardShowsRequestsAndJobs(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	shop, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	a.LoginAdmin()
	if body := a.Get("/").Body; !contains(body, "No requests in the last 30 days") || !contains(body, "No job runs in the last 30 days") ||
		!contains(body, "No open exceptions.") || !contains(body, "No failing jobs.") || strings.Count(body, `class="chart-svg"`) != 1 {
		t.Error("a dashboard without data should say so, not draw empty charts")
	}

	runs := jobsBatch(jobRunItem(`App\Jobs\SyncOrders`, "job", "default", "succeeded", 1, 40), jobRunItem(`App\Jobs\SyncOrders`, "job", "default", "timed_out", 1, 90))
	for _, payload := range []map[string]any{requestsPayload("GET", "/bookings/{id}"), runs} {
		if resp := a.Post(telemetryPath, key, testutil.MustJSON(t, payload)); resp.StatusCode != http.StatusAccepted {
			t.Fatalf("telemetry: %d %s", resp.StatusCode, resp.Body)
		}
	}
	a.WaitProcessed()
	body := a.Get("/").Body
	for _, want := range []string{
		`aria-label="Requests per day, last 30 days"`, "1/2/3xx: 2 · 4xx: 1 · 5xx: 1", `title="25% of requests"`,
		`aria-label="Job runs per day, last 30 days"`, "Succeeded: 1 · Retried: 0 · Failed: 1", `title="0 failed, 1 timed out"`,
	} {
		if !contains(body, want) {
			t.Errorf("dashboard is missing %q", want)
		}
	}

	// Another environment has none of them, and the page says what still counts.
	event := testutil.Stamp(testutil.Fixture(t, "type_error"))
	event["environment"] = "staging"
	a.PostEvent(eventsPath, key, event)
	a.WaitProcessed()
	setScope(t, a, shop.ID, "staging", "/")
	staging := a.Get("/").Body
	if !contains(staging, "No requests in the last 30 days") || !contains(staging, "Event totals and projects count every environment.") || !contains(staging, "TypeError") {
		t.Error("the dashboard should follow the environment")
	}
	setScope(t, a, shop.ID, "production", "/")
	if production := a.Get("/").Body; !contains(production, `title="25% of requests"`) || contains(production, `href="/issues/1"`) || !contains(production, "No open exceptions.") {
		t.Error("production should have the requests, but not staging's exception")
	}
}

func TestIssueTableBulkActionsAndAssignment(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)
	id := issueIDFor(t, a, "ModelNotFoundException")
	list := a.Get("/issues?sort=count")
	for _, want := range []string{`class="row-table issue-table"`, `data-select-all="issue-bulk"`, "Assign to me", "First seen", "Last seen"} {
		if !contains(list.Body, want) {
			t.Errorf("compact issues table is missing %q", want)
		}
	}
	if !contains(list.Body, `data-issue-tooltip=`) || !contains(list.Body, `title="`) {
		t.Error("issue message should be available before opening the issue")
	}
	if !contains(a.Get("/issues?assigned=unassigned").Body, `value="`+id+`"`) {
		t.Fatal("unassigned issue does not appear in Unassigned")
	}

	assigned := a.PostForm("/issues/"+id+"/assign", url.Values{"assigned": {"me"}, "next": {"/issues"}}, a.CSRF("/issues"))
	if assigned.Request.URL.Path != "/issues" {
		t.Fatalf("assignment returned to %s", assigned.Request.URL)
	}
	mine := a.Get("/issues?assigned=mine")
	if !contains(mine.Body, `value="`+id+`"`) {
		t.Fatal("assigned issue does not appear in Mine")
	}

	resolved := a.PostForm("/issues/bulk", url.Values{"id": {id}, "operation": {"resolved"}, "next": {"/issues?assigned=mine"}}, a.CSRF("/issues"))
	if resolved.Request.URL.Path != "/issues" || resolved.Request.URL.Query().Get("assigned") != "mine" {
		t.Fatalf("bulk action returned to %s", resolved.Request.URL)
	}
	if !contains(a.Get("/issues?status=resolved&assigned=mine").Body, `value="`+id+`"`) {
		t.Fatal("bulk resolve did not update the selected issue")
	}
}

func TestIssueDetailSummary(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)
	id := issueIDFor(t, a, "ModelNotFoundException")
	body := a.Get("/issues/" + id).Body
	for _, want := range []string{`class="facts card"`, "First seen", "Last seen", "Assigned to", "Environments", "Releases", `<span class="badge">Exception</span>`, `id="environments"`, `id="releases"`} {
		if !contains(body, want) {
			t.Errorf("issue detail is missing %q", want)
		}
	}
	// What went wrong comes before how often it happened.
	trace, trend := strings.Index(body, "Stack trace"), strings.Index(body, `class="chart-svg"`)
	if !regexp.MustCompile(`Last 30 days</span><strong[^>]*>2<`).MatchString(body) || !regexp.MustCompile(`Last 7 days</span><strong[^>]*>2<`).MatchString(body) {
		t.Error("the trend should say how many events it covers")
	}
	if trace < 0 || trend < 0 || trace > trend {
		t.Errorf("the stack trace (%d) should come before the trend (%d)", trace, trend)
	}
}

func TestThemeSwitchOnEveryPage(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	check := func(name, body string) {
		t.Helper()
		js, css := strings.Index(body, "/static/js/theme.js"), strings.Index(body, "/static/css/app.css")
		if js < 0 || css < 0 || js > css {
			t.Errorf("%s: theme.js must load before the stylesheet so the saved theme applies before paint", name)
		}
		for _, theme := range []string{"system", "light", "dark"} {
			if !contains(body, `data-theme-set="`+theme+`"`) {
				t.Errorf("%s: no %q button in the theme switch", name, theme)
			}
		}
	}
	check("login", a.Get("/login").Body)
	a.LoginAdmin()
	check("overview", a.Get("/").Body)
}

func TestV2SidebarShowsScopeAndGroupedMenus(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	body := a.Get("/").Body
	for _, want := range []string{
		`class="scope-switcher scope-menu"`, "All projects", "All environments",
		`aria-label="Main"`, ">Activity</p>", `aria-label="Manage"`, "Dashboard", "Issues", "Commands", "Settings",
	} {
		if !contains(body, want) {
			t.Errorf("v2 sidebar is missing %q", want)
		}
	}
	if !contains(body, `class="user-menu" data-menu`) || contains(body, `aria-hidden="true">...<`) {
		t.Error("the account menu should be a data-menu dropdown with an icon, not a text ellipsis")
	}
	// Exactly one item is current, also on pages below a menu item.
	current := regexp.MustCompile(`<li><a href="([^"]+)" aria-current="page">`)
	for path, want := range map[string]string{
		"/": "/", "/issues": "/issues", "/jobs": "/jobs", "/queue-failures": "/jobs", "/queue-failures/jobs": "/jobs",
		"/cache": "/cache", "/redis": "/redis", "/projects/new": "/projects", "/settings": "/settings",
	} {
		m := current.FindAllStringSubmatch(a.Get(path).Body, -1)
		if len(m) != 1 || m[0][1] != want {
			t.Errorf("%s: current menu items %v, want only %s", path, m, want)
		}
	}
	if contains(body, `class="topbar"`) || contains(body, `id="global-search"`) {
		t.Error("the global topbar and search should be removed")
	}
}

func TestV2InsightPagesShowHonestEmptyStates(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	requests := a.Get("/requests")
	for _, want := range []string{"Requests", "See which routes are busy, slow or failing", "never URLs"} {
		if !contains(requests.Body, want) {
			t.Errorf("Requests page is missing %q", want)
		}
	}
	jobs := a.Get("/jobs")
	for _, want := range []string{"Jobs", "See every queue job your app runs", "successful ones included", "/queue-failures"} {
		if !contains(jobs.Body, want) {
			t.Errorf("Jobs page is missing %q", want)
		}
	}
}

// Before job runs arrive, the Jobs page points to the failures Faultbox
// already has instead of inventing run counts.
func TestJobsPageEmptyStatePointsToQueueFailures(t *testing.T) {
	t.Parallel()
	empty := testutil.NewApp(t)
	empty.LoginAdmin()
	body := empty.Get("/jobs").Body
	if !contains(body, `href="/queue-failures/jobs"`) || contains(body, "in the last 30 days)") {
		t.Error("with no failures the empty state links to Failed jobs without a count")
	}

	a := appWithIssues(t)
	sum, err := a.Store().QueueSummary(t.Context(), 0, 30)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Failures == 0 {
		t.Fatal("fixtures should include failed jobs")
	}
	body = a.Get("/jobs").Body
	if want := "(" + strconv.FormatInt(sum.Failures, 10) + " in the last 30 days)"; !contains(body, want) {
		t.Errorf("empty state should mention the %d failures from Queue Failures", sum.Failures)
	}
	if contains(body, "metric-chart-value") {
		t.Error("no run numbers until job runs are collected")
	}
}
