package feature

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func TestOverviewProjectCardsHeatmapAndRange(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)

	body := a.Get("/").Body
	for _, want := range []string{
		`class="project-card card"`, "Shop", "Events · 7 days", "Unresolved", // project card
		`class="chart heatmap"`, `class="cell"`, "Show as table", "Less", "More", // activity heatmap
		`aria-current="true">30 days`, // default chart range
	} {
		if !contains(body, want) {
			t.Errorf("overview is missing %q", want)
		}
	}
	if n := strings.Count(body, `class="cell"`); n < 7*11 || n > 7*12 {
		t.Errorf("%d heatmap days, want 12 weeks up to today", n)
	}

	week := a.Get("/?range=7d").Body
	if n := strings.Count(week, `class="bar"`); n != 7 {
		t.Errorf("7-day range: %d columns, want 7", n)
	}
	if !contains(week, `aria-current="true">7 days`) {
		t.Error("the 7-day tab should be marked current")
	}
}

func TestIssueTableBulkActionsAndAssignment(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)
	id := issueIDFor(t, a, "ModelNotFoundException")
	list := a.Get("/issues?sort=count")
	for _, want := range []string{`class="data-table issue-table"`, `data-select-all="issue-bulk"`, "Assign to me", "First seen", "Last seen"} {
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
	for _, want := range []string{"Requests", "0 Routes", "No request telemetry yet", "No duration data yet", "No routes found"} {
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
	if contains(body, "Success rate") || contains(body, `class="stat-value"`) {
		t.Error("no run numbers until job runs are collected")
	}
}
