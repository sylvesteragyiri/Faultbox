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

// appWithIssues ingests every fixture through the API and logs in.
func appWithIssues(t *testing.T) *testutil.App {
	t.Helper()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	for _, name := range testutil.FixtureNames {
		ev := testutil.Stamp(testutil.Fixture(t, name))
		path := eventsPath
		if _, isJob := ev["job"]; isJob {
			path = queuePath
		}
		a.PostEvent(path, key, ev)
	}
	a.PostEvent(eventsPath, key, testutil.Stamp(testutil.Fixture(t, "model_not_found"))) // second occurrence
	a.WaitProcessed()
	a.LoginAdmin()
	return a
}

var issueLinkRe = regexp.MustCompile(`href="/issues/(\d+)"`)

// results returns only the results section of the issue list, so filter
// dropdown options don't count as matches.
func results(body string) string {
	if i := strings.Index(body, `id="issue-results"`); i >= 0 {
		return body[i:]
	}
	return ""
}

func issueIDFor(t *testing.T, a *testutil.App, query string) string {
	t.Helper()
	page := a.Get("/issues?status=all&category=all&q=" + url.QueryEscape(query))
	m := issueLinkRe.FindStringSubmatch(page.Body)
	if m == nil {
		t.Fatalf("no issue found for %q", query)
	}
	return m[1]
}

func TestIssueListShowsAndFilters(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)

	page := a.Get("/issues")
	page.Body = results(page.Body)
	if page.StatusCode != http.StatusOK {
		t.Fatalf("status %d", page.StatusCode)
	}
	for _, want := range []string{"ModelNotFoundException", "UniqueConstraintViolationException", "TypeError", "ErrorException"} {
		if !contains(page.Body, want) {
			t.Errorf("issue list is missing %s", want)
		}
	}
	if contains(page.Body, "SyncInvoiceToXero") {
		t.Error("failed jobs belong to their own view, not the default error list")
	}
	if n := strings.Count(page.Body, `class="spark"`); n != 4 {
		t.Errorf("%d sparklines, want one per issue (4)", n)
	}

	jobs := a.Get("/issues?category=queue_failure")
	jobs.Body = results(jobs.Body)
	if !contains(jobs.Body, "SyncInvoiceToXero") || !contains(jobs.Body, "ProcessPodcast") || contains(jobs.Body, "TypeError") {
		t.Fatal("failed-jobs filter is wrong")
	}

	search := a.Get("/issues?q=NotFound")
	search.Body = results(search.Body)
	if !contains(search.Body, "ModelNotFoundException") || contains(search.Body, "TypeError") {
		t.Fatal("search for NotFound is wrong")
	}

	none := a.Get("/issues?q=no-such-error-anywhere")
	if !contains(none.Body, "No matching issues") || !contains(none.Body, "Clear filters") {
		t.Fatal("empty search result has no empty state")
	}

	// The environment comes from the sidebar switcher, not the URL.
	setScope(t, a, 0, "staging", "/issues")
	staging := results(a.Get("/issues").Body)
	if !contains(staging, "TypeError") || contains(staging, "ModelNotFoundException") {
		t.Fatal("environment scope is wrong")
	}
	if ignored := results(a.Get("/issues?env=production").Body); !contains(ignored, "TypeError") || contains(ignored, "ModelNotFoundException") {
		t.Fatal("an env URL parameter should not override the switcher")
	}
}

func TestIssueFilterReturnsFragmentForHTMX(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, a.Server.URL+"/issues?q=TypeError", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "issue-results")
	resp := testutil.Do(t, a.Client, req)

	if resp.StatusCode != http.StatusOK || contains(resp.Body, "<html") || !contains(resp.Body, `id="issue-results"`) {
		t.Fatalf("expected only the results fragment, got %d:\n%.300s", resp.StatusCode, resp.Body)
	}
	if !contains(resp.Body, "TypeError") || contains(resp.Body, "ModelNotFoundException") {
		t.Fatal("fragment has the wrong results")
	}
}

func TestIssueDetailPage(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)
	id := issueIDFor(t, a, "UniqueConstraintViolation")

	page := a.Get("/issues/" + id)
	if page.StatusCode != http.StatusOK {
		t.Fatalf("status %d", page.StatusCode)
	}
	body := page.Body
	for _, want := range []string{
		"UniqueConstraintViolationException",
		`class="frame frame-app"`,                      // in-app frames highlighted
		"App\\Actions\\Fortify\\CreateNewUser::create", // with class::function
		"app/Actions/Fortify/CreateNewUser.php:34",     // and a release-independent path
		"framework frames",                             // vendor frames collapsed
		"<details>",
		"https://shop.example.com/register", // request
		"User-Agent",
		"Environments", "production", "Releases", "2026.11.1", // breakdowns
		`class="chart-svg"`, // trend chart
		"Show as table",
		"[redacted]", // scrubbed context
	} {
		if !contains(body, strings.ReplaceAll(want, "\\", "\\")) {
			t.Errorf("detail page is missing %q", want)
		}
	}
	for _, secret := range []string{"hunter2hunter2", "laravel_session", "secret-token"} {
		if contains(body, secret) {
			t.Errorf("detail page shows %q", secret)
		}
	}

	if resp := a.Get("/issues/999999"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown issue: status %d", resp.StatusCode)
	}
	if resp := a.Get("/issues/" + id + "?event=00000000-0000-0000-0000-000000000000"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown event: status %d", resp.StatusCode)
	}
}

func TestQueueIssueDetailShowsFailedJobs(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)
	id := issueIDFor(t, a, "SyncInvoiceToXero")

	body := a.Get("/issues/" + id).Body
	for _, want := range []string{"Failed jobs", "integrations", "redis", "terminal", "<h3>Job</h3>"} {
		if !contains(body, want) {
			t.Errorf("queue issue page is missing %q", want)
		}
	}
	if contains(body, "xero-secret-token") {
		t.Error("job payload secret is shown")
	}
}

func TestEventSelection(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)
	id := issueIDFor(t, a, "ModelNotFoundException")

	body := a.Get("/issues/" + id).Body
	m := regexp.MustCompile(`<td class="nowrap"><a href="[^"]*\?event=([0-9a-f-]{36})#event"`).FindAllStringSubmatch(body, -1)
	if len(m) != 2 {
		t.Fatalf("%d event links, want 2", len(m))
	}
	latest, oldest := m[0][1], m[1][1]
	older := a.Get("/issues/" + id + "?event=" + oldest)
	if older.StatusCode != http.StatusOK || !contains(older.Body, `class="selected"`) {
		t.Fatalf("selecting an event: status %d", older.StatusCode)
	}

	// Newer and Older step through the events and stop at either end.
	link := func(rel, uuid string) string {
		return `rel="` + rel + `" href="/issues/` + id + `?event=` + uuid + `#event"`
	}
	if !contains(body, "Latest event") || !contains(body, link("next", oldest)) || contains(body, `rel="prev"`) {
		t.Error("the latest event should link only to the older one")
	}
	if contains(older.Body, "Latest event") || !contains(older.Body, link("prev", latest)) || contains(older.Body, `rel="next"`) {
		t.Error("the oldest event should link only to the newer one")
	}
}

// Each event shows the job it came from, not the issue's first one.
func TestQueueIssueShowsTheSelectedEventsJob(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)
	id := issueIDFor(t, a, "SyncInvoiceToXero")
	body := a.Get("/issues/" + id).Body
	uuid := regexp.MustCompile(`class="selected">\s*<td class="nowrap"><a href="[^"]*\?event=([0-9a-f-]{36})`).FindStringSubmatch(body)
	job := regexp.MustCompile(`href="(/queue-failures/\d+)">Open failed job`).FindStringSubmatch(body)
	if uuid == nil || job == nil {
		t.Fatalf("the selected event and its job should be linked: %v, %v", uuid, job)
	}
	if !contains(a.Get(job[1]).Body, uuid[1]) {
		t.Error("the job link opens a different event's job")
	}
	if strings.Count(body, "<table") != 3 { // job fields, failed jobs, chart data
		t.Errorf("%d tables; failed jobs and events should share one", strings.Count(body, "<table"))
	}
}

func TestAssignFromIssuePage(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)
	path := "/issues/" + issueIDFor(t, a, "ModelNotFoundException")
	for _, step := range []struct{ assigned, want, button string }{
		{"me", "You", "Unassign"},
		{"none", "Nobody", "Assign to me"},
	} {
		resp := a.PostForm(path+"/assign", url.Values{"assigned": {step.assigned}, "next": {path}}, a.CSRF(path))
		if resp.StatusCode != http.StatusOK || resp.Request.URL.Path != path {
			t.Fatalf("assign %s: %d at %s", step.assigned, resp.StatusCode, resp.Request.URL)
		}
		if !contains(resp.Body, step.want) || !contains(resp.Body, ">"+step.button+"</button>") {
			t.Errorf("after assigning %s the page should say %q and offer %q", step.assigned, step.want, step.button)
		}
	}
	// Anything but this issue or the list falls back to the list.
	for _, next := range []string{"https://evil.example/issues", "//evil.example", "/settings", path + "/../../settings"} {
		resp := a.PostForm(path+"/assign", url.Values{"assigned": {"me"}, "next": {next}}, a.CSRF(path))
		if resp.Request.URL.Path != "/issues" || resp.Request.URL.Host != strings.TrimPrefix(a.Server.URL, "http://") {
			t.Errorf("next=%q went to %s", next, resp.Request.URL)
		}
	}
}

// Exit criterion: issues can be resolved, ignored and reopened.
func TestResolveIgnoreReopen(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)
	id := issueIDFor(t, a, "TypeError")
	path := "/issues/" + id

	htmxPost := func(status string) testutil.Response {
		csrf := a.CSRF(path)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, a.Server.URL+path+"/status",
			strings.NewReader(url.Values{"status": {status}}.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		req.Header.Set("X-CSRF-Token", csrf)
		return testutil.Do(t, a.Client, req)
	}

	resp := htmxPost("resolved")
	if resp.StatusCode != http.StatusOK || contains(resp.Body, "<html") || !contains(resp.Body, "Resolved") || !contains(resp.Body, "Reopen") {
		t.Fatalf("resolve: %d\n%s", resp.StatusCode, resp.Body)
	}
	if list := a.Get("/issues"); contains(results(list.Body), "TypeError") {
		t.Fatal("resolved issue still listed as unresolved")
	}
	if list := a.Get("/issues?status=resolved"); !contains(results(list.Body), "TypeError") {
		t.Fatal("resolved issue missing from the resolved filter")
	}

	resp = htmxPost("unresolved")
	if !contains(resp.Body, "Unresolved") || !contains(resp.Body, "Ignore") {
		t.Fatalf("reopen: %s", resp.Body)
	}

	resp = htmxPost("ignored")
	if !contains(resp.Body, "Ignored") || !contains(resp.Body, "New events are still counted") {
		t.Fatalf("ignore: %s", resp.Body)
	}

	// Without HTMX the form redirects back to the issue.
	form := a.PostForm(path+"/status", url.Values{"status": {"resolved"}}, a.CSRF(path))
	if form.Request.URL.Path != path || !contains(form.Body, "Reopens automatically") {
		t.Fatalf("plain form: ended at %s", form.Request.URL.Path)
	}

	if bad := a.PostForm(path+"/status", url.Values{"status": {"deleted"}}, a.CSRF(path)); bad.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown status: %d", bad.StatusCode)
	}
	if noToken := a.PostForm(path+"/status", url.Values{"status": {"ignored"}}, ""); noToken.StatusCode != http.StatusForbidden {
		t.Fatalf("missing CSRF token: %d", noToken.StatusCode)
	}
}

func TestDashboardShowsTrendAndRecent(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)
	// The same job failing again is still one failing job.
	_, key := testutil.NewProjectKey(t, a.Store(), "Admin")
	for range 2 {
		a.PostEvent(queuePath, key, testutil.Stamp(testutil.Fixture(t, "job_timeout")))
	}
	a.WaitProcessed()

	body := a.Get("/").Body
	exceptions, failing, found := strings.Cut(body, `id="failing-heading"`)
	if !found {
		t.Fatal("no list of failing jobs")
	}
	for _, want := range []string{`class="chart-svg"`, `data-tip="`, "Failed jobs", "Recent exceptions", "ModelNotFoundException", "new today"} {
		if !contains(exceptions, want) {
			t.Errorf("dashboard is missing %q", want)
		}
	}
	if contains(exceptions, "SyncInvoiceToXero") {
		t.Error("failed jobs have a list of their own")
	}
	if n := strings.Count(failing, ">SyncInvoiceToXero</a>"); n != 2 { // one per project
		t.Errorf("the failing job is listed %d times, want once per project", n)
	}
	if !contains(failing, "2 events") || !issueLinkRe.MatchString(failing) || !contains(body, `href="/queue-failures"`) {
		t.Error("failing jobs should show how often they failed and link to their issue and the queue pages")
	}
}

func TestIssueToolbarMenusAndBulkSelect(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)

	body := a.Get("/issues").Body
	if contains(body, `class="js-filter" name="project"`) || contains(body, `class="js-filter" name="env"`) {
		t.Error("project and environment are chosen in the sidebar switcher, not the issue filters")
	}
	for _, want := range []string{
		`id="issue-filters"`, `id="issue-status-menu"`, `<strong>Open</strong>`, // one status dropdown
		`aria-current="page">Open`, `>Unassigned</a>`, `>Mine</a>`, `>Resolved</a>`, `>Ignored</a>`, `>All statuses</a>`,
		`class="menu filter-menu menu-end"`, `name="release"`, `name="sort" value="last_seen"`, // filters menu, and the sort kept by a search
		`id="issue-sort-menu"`, `<strong>Most recent</strong>`, `href="/issues?sort=count"`, `href="/issues?sort=first_seen"`, // one sort dropdown
		`data-clear="#issue-search"`,
		`<select name="operation" required`, `>Bulk action</option>`, `value="assign_me">Assign to me`, // one action dropdown
	} {
		if !contains(body, want) {
			t.Errorf("issue list is missing %q", want)
		}
	}
	if contains(body, `name="operation" value="resolved"`) || contains(body, `value="unresolved">Reopen`) {
		t.Error("bulk actions should be one dropdown, without Reopen on the open list")
	}
	if contains(body, `class="filter-chips"`) || !contains(body, `class="menu-count" hidden`) {
		t.Error("no filter chips or count without filters")
	}

	if !contains(a.Get("/issues?status=resolved").Body, `<strong>Resolved</strong>`) {
		t.Error("the status menu should name the Resolved view")
	}
	all := a.Get("/issues?status=all").Body
	if !contains(all, `value="unresolved">Reopen`) || !contains(all, `value="resolved">Resolve`) {
		t.Error("the all-status list should offer both Resolve and Reopen")
	}
	if !contains(a.Get("/issues?assigned=mine").Body, `<strong>Mine</strong>`) {
		t.Error("the status menu should name the Mine view")
	}

	filtered := a.Get("/issues?type=TypeError&range=7d").Body
	list := results(filtered)
	for _, want := range []string{`class="filter-chips"`, `TypeError <span`, `7 days`, `href="/issues?range=7d"`, `href="/issues?type=TypeError"`} {
		if !contains(list, want) {
			t.Errorf("filtered list is missing chip markup %q", want)
		}
	}
	if !contains(filtered, `class="menu-count">2<`) {
		t.Error("the Filters button should count two active filters")
	}

	// Bulk actions need an action.
	id := issueIDFor(t, a, "TypeError")
	if bad := a.PostForm("/issues/bulk", url.Values{"id": {id}, "operation": {""}, "next": {"/issues"}}, a.CSRF("/issues")); bad.StatusCode != http.StatusBadRequest {
		t.Errorf("bulk action without an operation: %d", bad.StatusCode)
	}
	reopened := a.PostForm("/issues/bulk", url.Values{"id": {id}, "operation": {"ignored"}, "next": {"/issues"}}, a.CSRF("/issues"))
	if reopened.StatusCode != http.StatusOK || !contains(results(a.Get("/issues?status=ignored").Body), "TypeError") {
		t.Fatal("bulk ignore did not apply")
	}
	if a.PostForm("/issues/bulk", url.Values{"id": {id}, "operation": {"unresolved"}, "next": {"/issues"}}, a.CSRF("/issues")); !contains(results(a.Get("/issues").Body), "TypeError") {
		t.Fatal("bulk reopen did not apply")
	}
}

func TestIssueListCountsAndColumns(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)
	tab := func(label string, n int) string {
		return label + ` <span class="tab-count">` + strconv.Itoa(n) + `</span>`
	}

	// 4 exceptions and 2 failed jobs.
	body := a.Get("/issues").Body
	for _, want := range []string{
		tab("Exceptions", 4), tab("Failed jobs", 2), tab("Notifications", 0), tab("All", 6),
		"<span>4 issues<",
		`<th class="last-col" aria-sort="descending">`,
	} {
		if !contains(body, want) {
			t.Errorf("issue list is missing %q", want)
		}
	}
	// Only one project: naming it on every row would be noise.
	if contains(body, `class="issue-project"`) {
		t.Error("rows should name the project only when several are listed")
	}

	// The counts follow the search, so an empty tab points at the matches elsewhere.
	job := a.Get("/issues?q=SyncInvoiceToXero").Body
	if !contains(job, tab("Exceptions", 0)) || !contains(job, tab("Failed jobs", 1)) {
		t.Error("tab counts should follow the search")
	}
	if !contains(job, "No matching issues") || !contains(job, `href="/issues?category=all&amp;q=SyncInvoiceToXero">1 in All</a>`) {
		t.Error("an empty tab should link to the matches in All")
	}
	if sorted := a.Get("/issues?sort=count").Body; !contains(sorted, `<th class="num count-col" aria-sort="descending">`) || !contains(sorted, "<strong>Most frequent</strong>") {
		t.Error("the sorted column and the sort menu should both show the current sort")
	}
}

func TestIssueListNamesTheProjectAcrossProjects(t *testing.T) {
	t.Parallel()
	a, shop, _ := appWithTwoProjects(t)
	all := results(a.Get("/issues").Body)
	for _, name := range []string{"Shop", "Admin"} {
		if !contains(all, `<span class="issue-project">`+name+`</span>`) {
			t.Errorf("the all-projects list should name %s on its issue", name)
		}
	}
	setScope(t, a, shop, "", "/issues")
	if contains(a.Get("/issues").Body, `class="issue-project"`) {
		t.Error("one selected project is already named in the sidebar")
	}
}

func TestIssueFragmentRefreshesMenusOutOfBand(t *testing.T) {
	t.Parallel()
	a := appWithIssues(t)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, a.Server.URL+"/issues?q=TypeError&range=7d", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "issue-results")
	body := testutil.Do(t, a.Client, req).Body

	for _, want := range []string{
		`id="issue-tabs" class="issue-tabs" aria-label="Issue type" hx-swap-oob="true"`,
		`id="issue-status-menu" class="menu status-menu" data-menu hx-swap-oob="true"`,
		`id="issue-filter-count" class="menu-count" hx-swap-oob="true">1<`,
		`id="issue-sort-menu" class="menu sort-menu menu-end" data-menu hx-swap-oob="true"`,
		`href="/issues?q=TypeError&amp;range=7d&amp;sort=count"`,      // and so do the sort links
		`href="/issues?q=TypeError&amp;range=7d&amp;status=resolved"`, // status links keep the new search
	} {
		if !contains(body, want) {
			t.Errorf("fragment is missing %q", want)
		}
	}
	if full := a.Get("/issues"); contains(full.Body, "hx-swap-oob") {
		t.Error("a full page should not carry out-of-band swaps")
	}
}
