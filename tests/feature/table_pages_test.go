package feature

import (
	"fmt"
	"maps"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// repeated returns n copies of a list's first item, each changed by edit.
func repeated(payload map[string]any, list string, n int, edit func(i int, item map[string]any)) {
	first := payload[list].([]any)[0].(map[string]any)
	items := make([]any, n)
	for i := range items {
		item := maps.Clone(first)
		edit(i, item)
		items[i] = item
	}
	payload[list] = items
}

// Every table per name has pages, whose links keep the search, the order and
// the range.
func TestTablesPerNameHavePages(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")

	const n = 120
	name := func(i int) string { return fmt.Sprintf("row%03d", i) }
	var notes, mails, commands, jobs, cache []map[string]any
	var tasks []any
	for i := range n {
		notes = append(notes, map[string]any{"id": testutil.NewEventID(), "timestamp": time.Now().UTC().Format(time.RFC3339Nano),
			"notification": `App\Notifications\` + name(i), "channel": "slack", "notifiable": `App\Models\User`, "status": "sent"})
		mails = append(mails, mailItem(`App\Mail\`+name(i), "smtp", "sent", 1))
		commands = append(commands, commandItem("app:"+name(i), 0, 100, ""))
		jobs = append(jobs, jobRunItem(`App\Jobs\`+name(i), "job", "default", "succeeded", 1, 100))
		cache = append(cache, cacheItem("redis", name(i), 5, 5, 5, 0, 0))
		tasks = append(tasks, scheduledItem(i, "command", "app:"+name(i), "", "0 0 * * *", time.Hour))
	}
	batch := telemetryBatch("production", notes, mails, commands)
	batch["jobs"], batch["cache"], batch["scheduled_tasks"] = jobs, cache, tasks
	sendOutgoing(t, a, key, batch)

	outgoing := outgoingPayload("x.example.com")
	repeated(outgoing, "outgoing", n, func(i int, item map[string]any) { item["host"] = name(i) + ".example.com" })
	sendOutgoing(t, a, key, outgoing)
	requests := requestsPayload("GET", "/x")
	repeated(requests, "requests", n, func(i int, item map[string]any) { item["route"] = "/" + name(i) })
	sendOutgoing(t, a, key, requests)
	queries := queriesPayload("select 1", "mysql")
	repeated(queries, "queries", n, func(i int, item map[string]any) { item["sql"] = "select * from " + name(i) + "x" }) // digits at the end could be masked
	repeated(queries, "query_sources", n, func(i int, item map[string]any) { item["name"] = "GET /" + name(i) })
	sendOutgoing(t, a, key, queries)
	a.WaitProcessed()
	a.LoginAdmin()

	row := regexp.MustCompile(`row\d{3}`)
	next, prev := regexp.MustCompile(`id="table-next" rel="next" href="([^"]+)"`), regexp.MustCompile(`id="table-prev" rel="prev" href="([^"]+)"`)
	link := func(re *regexp.Regexp, body string) string {
		if m := re.FindStringSubmatch(body); m != nil {
			return strings.ReplaceAll(m[1], "&amp;", "&")
		}
		return ""
	}
	// table is the page's list of names, without the charts and summaries.
	table := func(body string) (string, []string) {
		_, body, _ = strings.Cut(body, `id="table-results"`)
		body, _, _ = strings.Cut(body, "</table>")
		var names []string
		for _, tr := range strings.Split(body, "<tr>")[1:] {
			if m := row.FindString(plainSQL(tr)); m != "" {
				names = append(names, m)
			}
		}
		return body, names
	}

	for _, tc := range []struct {
		path, sort, rows string // sort is the column of the names
		size             int
	}{
		{"/requests", "route", "routes", 50},
		{"/queries", "query", "queries", 50},
		{"/queries?view=sources", "source", "requests and jobs", 50},
		{"/outgoing", "host", "hosts", 50},
		{"/jobs", "job", "jobs", 50},
		{"/schedule", "task", "tasks", 50},
		{"/commands", "command", "commands", 50},
		{"/app-notifications", "name", "notifications", 50},
		{"/mail", "name", "mailables", 50},
		{"/cache", "key", "patterns", 100},
	} {
		t.Run(tc.path, func(t *testing.T) {
			sep := "?"
			if strings.Contains(tc.path, "?") {
				sep = "&"
			}
			state := sep + "q=row&range=7d&sort=" + tc.sort
			body := a.Get(tc.path + state).Body
			if link(prev, body) != "" || !contains(body, fmt.Sprintf("1–%d of %d %s", tc.size, n, tc.rows)) {
				t.Errorf("the first page should say so and have none before it")
			}

			// Following Next lists every name once, in order.
			var all []string
			var last, second string
			for pages := 0; ; pages++ {
				_, names := table(body)
				all = append(all, names...)
				to := link(next, body)
				if to == "" || pages > 5 {
					break
				}
				for _, want := range []string{"q=row", "range=7d", "sort=" + tc.sort} {
					if !strings.Contains(to, want) {
						t.Errorf("Next forgets %s: %s", want, to)
					}
				}
				if second == "" {
					second = to
				}
				last, body = to, a.Get(to).Body
			}
			if len(all) != n {
				t.Fatalf("the pages list %d names, want %d", len(all), n)
			}
			for i, got := range all {
				if got != name(i) {
					t.Fatalf("name %d is %s", i, got)
				}
			}
			if _, names := table(a.Get(link(prev, a.Get(second).Body)).Body); len(names) != tc.size || names[0] != name(0) {
				t.Errorf("Previous should go back to the first page: %v", names)
			}
			if !contains(a.Get(last).Body, fmt.Sprintf("–%d of %d %s", n, n, tc.rows)) {
				t.Error("the last page should end with the last row")
			}

			// Another order, range or search starts over.
			page2 := a.Get(second).Body
			for _, m := range regexp.MustCompile(`id="sort-[^>]+>`).FindAllString(page2, -1) {
				if strings.Contains(m, "page=") {
					t.Errorf("a new order should start on the first page: %s", m)
				}
			}
			if _, ranges, ok := strings.Cut(page2, `id="range-nav"`); !ok || strings.Contains(strings.SplitN(ranges, "</nav>", 2)[0], "page=") {
				t.Error("a new range should start on the first page")
			}
			if contains(page2, `name="page"`) {
				t.Error("a new search should start on the first page")
			}
			// Pages that don't exist show the first one.
			for _, page := range []string{"9", "0", "-1", "x", "99999999999999999999"} {
				if _, names := table(a.Get(tc.path + state + "&page=" + page).Body); len(names) != tc.size || names[0] != name(0) {
					t.Errorf("page=%s lists %d names", page, len(names))
				}
			}
			if body := a.Get(tc.path + sep + "q=row00").Body; contains(body, "row-pager") {
				t.Error("one page needs no links to others")
			}
			if body := a.Get(tc.path + sep + "q=nothing-like-it&page=2").Body; !contains(body, "Nothing matches") {
				t.Error("an unmatched search should say so on any page")
			}
		})
	}

	// The lists below a table keep its page, and the filters start over.
	if body := a.Get("/commands?page=2").Body; !contains(body, `href="/commands?page=2&amp;runs=all#runs"`) {
		t.Error("switching the runs list should keep the table's page")
	}
	if body := a.Get("/queries?page=2").Body; !contains(body, `href="/queries?repeated=1"`) || !contains(body, `href="/queries?view=sources"`) {
		t.Error("a filter or another table should start on the first page")
	}
	// A page number alone no longer opens the runs of these two.
	for _, path := range []string{"/jobs", "/schedule"} {
		if body := a.Get(path + "?page=2").Body; !contains(body, "51–100 of 120") {
			t.Errorf("%s?page=2 should be the table's second page", path)
		}
	}
}
