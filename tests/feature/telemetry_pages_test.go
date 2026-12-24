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

var statsRows = regexp.MustCompile(`(?s)<table id="stats-rows".*?</table>`)

// seedDeliveries sends mail and commands with repeated and one-off failures.
func seedDeliveries(t *testing.T) *testutil.App {
	t.Helper()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	refused := mailItem(`App\Mail\InvoiceReceipt`, "ses", "failed", 2)
	refused["error"] = map[string]any{"type": `Aws\Ses\SesException`, "message": "Email address is not verified"}
	b := telemetryBatch("production", nil,
		[]map[string]any{
			mailItem(`App\Mail\EmailOTP`, "smtp", "failed", 1), mailItem(`App\Mail\EmailOTP`, "smtp", "failed", 1),
			mailItem(`App\Mail\EmailOTP`, "smtp", "failed", 1),
			mailItem(`App\Mail\EmailOTP`, "smtp", "sent", 1), mailItem(`App\Mail\EmailOTP`, "smtp", "sent", 1),
			mailItem(`App\Mail\EmailOTP`, "smtp", "sent", 1), mailItem(`App\Mail\EmailOTP`, "smtp", "sent", 1),
			refused,
			mailItem(`App\Mail\Welcome_Back`, "log", "sent", 1),
		},
		[]map[string]any{
			commandItem("app:sync-orders", 1, 100, "Deadlock found"), commandItem("app:sync-orders", 1, 100, "Deadlock found"),
			commandItem("app:report", 0, 9000, ""), commandItem("app:prune", 2, 5, ""),
		})
	if resp := a.Post(telemetryPath, key, testutil.MustJSON(t, b)); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("accept: %d %s", resp.StatusCode, resp.Body)
	}
	a.LoginAdmin()
	return a
}

func TestFailuresAreGroupedByReason(t *testing.T) {
	t.Parallel()
	a := seedDeliveries(t)

	mail := a.Get("/mail").Body
	if !contains(mail, "Why they failed") || strings.Count(mail, `<td class="row-cell reason-cell">`) != 2 {
		t.Error("mail: four failures with two reasons should be two rows")
	}
	if !contains(mail, `<td class="num"><strong>3</strong></td>`) || !contains(mail, "2 recipients") {
		t.Error("mail: want the repeated reason counted and the recipients named")
	}
	one := a.Get("/mail?runs=failed").Body
	if !contains(one, "Recent failures") || strings.Count(one, `<td class="row-cell reason-cell">`) != 4 {
		t.Error("mail: the one by one list should have all four failures")
	}

	cmds := a.Get("/commands").Body
	if strings.Count(cmds, `<td class="row-cell reason-cell">`) != 2 || !contains(cmds, `<td class="num"><strong>2</strong></td>`) {
		t.Error("commands: want two reasons, one of them twice")
	}
	if !contains(cmds, "No error message was reported.") || !contains(cmds, "exit 2") {
		t.Error("commands: a run that failed without an error should say so")
	}
	// An unknown list falls back to the default one.
	if !contains(a.Get("/commands?runs=bogus").Body, "Why commands failed") {
		t.Error("an unknown list should show the reasons")
	}
}

func TestTelemetryTablesSearchAndSort(t *testing.T) {
	t.Parallel()
	a := seedDeliveries(t)
	table := func(path string) string {
		t.Helper()
		rows, _, _ := strings.Cut(tableResults(a.Get(path).Body), "</table>")
		return rows
	}

	// Search matches the class or the mailer, ignoring case.
	for _, q := range []string{"emailotp", "SMTP"} {
		if rows := table("/mail?q=" + q); !contains(rows, "EmailOTP") || contains(rows, "InvoiceReceipt") {
			t.Errorf("mail search %q: %s", q, rows)
		}
	}
	// % and _ are text, not wildcards.
	if rows := table("/mail?q=_"); !contains(rows, "Welcome_Back") || contains(rows, "EmailOTP") {
		t.Errorf("an underscore should match only itself: %s", rows)
	}
	none := a.Get("/mail?q=" + url.QueryEscape(`%<b>`)).Body
	if !contains(none, "Nothing matches") || !contains(none, "%&lt;b&gt;") || contains(none, "%<b>") {
		t.Error("a search without results should say so and escape the text")
	}
	if !contains(none, "Why they failed") {
		t.Error("the search narrows only its own table")
	}

	order := func(path, first, second string) {
		t.Helper()
		rows := table(path)
		i, j := strings.Index(rows, first), strings.Index(rows, second)
		if i < 0 || j < 0 || i > j {
			t.Errorf("%s: want %s before %s (%d, %d)", path, first, second, i, j)
		}
	}
	order("/mail", "EmailOTP", "InvoiceReceipt")
	order("/mail?sort=rate", "InvoiceReceipt", "EmailOTP") // 1 of 1 against 3 of 7
	order("/mail?sort=bogus", "EmailOTP", "InvoiceReceipt")
	order("/mail?sort=rate&dir=asc", "EmailOTP", "InvoiceReceipt")
	order("/mail?sort=name&dir=desc", "InvoiceReceipt", "EmailOTP")
	order("/mail?sort=channel", "InvoiceReceipt", "EmailOTP") // ses, smtp
	order("/mail?sort=busiest", "EmailOTP", "Welcome_Back")

	// Links keep the state they don't change.
	page := a.Get("/mail?range=7d&q=otp&sort=rate&runs=failed").Body
	for _, want := range []string{
		`href="/mail?q=otp&amp;range=14d&amp;runs=failed&amp;sort=rate"`,
		`href="/mail?q=otp&amp;range=7d&amp;sort=rate#runs"`,
		`<input type="hidden" name="range" value="7d">`, `<input type="hidden" name="runs" value="failed">`,
	} {
		if !contains(page, want) {
			t.Errorf("mail page is missing %q", want)
		}
	}
}

func TestCommandsPage(t *testing.T) {
	t.Parallel()
	a := seedDeliveries(t)
	body := a.Get("/commands").Body
	for _, want := range []string{
		`<strong class="metric-chart-value">4</strong>`, "3 (75%)", "Up to 9 s", "Average: 2.3 s · Slowest: 9 s", // figures and tooltips
		"</svg>3 commands</h2>", `aria-sort="descending" title="Exit code other than 0"><a id="sort-failing"`,
		`<span class="badge badge-off">exit 2</span>`, `<span class="muted">exit 0</span>`, "Deadlock found", "Shop · production",
	} {
		if !contains(body, want) {
			t.Errorf("the page is missing %q", want)
		}
	}
	if contains(body, "p95") {
		t.Error("commands have no p95, so the page shouldn't show one")
	}

	order := func(path, first, second string) {
		t.Helper()
		body := a.Get(path).Body
		i, j := strings.Index(body, `title="`+first+`"`), strings.Index(body, `title="`+second+`"`)
		if i < 0 || j < 0 || i > j {
			t.Errorf("%s: want %s before %s (%d, %d)", path, first, second, i, j)
		}
	}
	order("/commands", "app:sync-orders", "app:report")
	order("/commands?sort=nonsense&dir=up", "app:sync-orders", "app:report")
	order("/commands?sort=slowest", "app:report", "app:sync-orders")
	order("/commands?sort=slowest&dir=asc", "app:sync-orders", "app:report")
	order("/commands?sort=command", "app:prune", "app:report")

	// Links and the search keep the state they don't change.
	body = a.Get("/commands?range=7d&q=APP&sort=total&runs=all").Body
	for _, want := range []string{
		`href="/commands?q=APP&amp;range=14d&amp;runs=all&amp;sort=total"`,
		`href="/commands?dir=asc&amp;q=APP&amp;range=7d&amp;runs=all&amp;sort=total"`,
		`href="/commands?q=APP&amp;range=7d&amp;sort=total#runs"`,
		`<input type="hidden" name="runs" value="all">`, `<input type="hidden" name="sort" value="total">`, "Recent runs",
	} {
		if !contains(body, want) {
			t.Errorf("the page is missing %q", want)
		}
	}
	body = a.Get("/commands?q=" + url.QueryEscape(`%<b>`)).Body
	if !contains(body, "Nothing matches “%&lt;b&gt;”") || !contains(body, "</svg>0 commands</h2>") || !contains(body, "Why commands failed") {
		t.Error("a search without results should say so, escaped, and narrow only its own table")
	}
}

func TestJobAndCacheTablesSearchAndSort(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	p, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	run := func(name, queue, outcome string, ms int64) store.NewJobRun {
		return store.NewJobRun{
			UUID: testutil.NewEventID(), JobUUID: testutil.NewEventID(), Attempt: 1, Environment: "production",
			JobName: name, Kind: "job", Queue: queue, Connection: "redis", Outcome: outcome, DurationMs: ms, StartedAt: time.Now().Add(-time.Minute),
		}
	}
	if _, _, err := a.Store().IngestTelemetry(context.Background(), p.ID, store.TelemetryBatch{BatchID: testutil.NewEventID(), Jobs: []store.NewJobRun{
		run(`App\Jobs\SyncInvoice`, "billing", store.JobFailed, 10),
		run(`App\Jobs\ResizeImage`, "media", store.JobSucceeded, 4000), run(`App\Jobs\ResizeImage`, "media", store.JobSucceeded, 4000),
	}}); err != nil {
		t.Fatal(err)
	}
	a.Post(telemetryPath, key, testutil.MustJSON(t, cacheBatch("production", cacheItem("redis", "users:*", 5, 1, 0, 0, 0), cacheItem("file", "reports:*", 1, 0, 0, 0, 0))))
	a.LoginAdmin()
	table := func(path string) string { t.Helper(); return statsRows.FindString(a.Get(path).Body) }

	jobs := func(path string) string {
		t.Helper()
		_, rows, _ := strings.Cut(a.Get(path).Body, `id="table-results"`)
		return rows
	}
	if rows := jobs("/jobs"); strings.Index(rows, "SyncInvoice") > strings.Index(rows, "ResizeImage") {
		t.Error("failing jobs come first by default")
	}
	for _, sort := range []string{"busiest", "slowest"} {
		if rows := jobs("/jobs?sort=" + sort); strings.Index(rows, "SyncInvoice") < strings.Index(rows, "ResizeImage") {
			t.Errorf("sort=%s: ResizeImage should come first", sort)
		}
	}
	if rows := jobs("/jobs?q=media"); !contains(rows, "ResizeImage") || contains(rows, "SyncInvoice") {
		t.Error("jobs search should match the queue name")
	}
	if rows := table("/cache?q=file"); !contains(rows, "reports:*") || contains(rows, "users:*") {
		t.Error("cache search should match the store name")
	}
	if page := a.Get("/cache").Body; !contains(page, "Hit rate per day") || !contains(page, "83% hits") && !contains(page, "86% hits") {
		t.Error("the cache page should chart the hit rate")
	}
}

func TestTelemetryPagesKeepTheRangePickerWhenARangeIsEmpty(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	p, _ := testutil.NewProjectKey(t, a.Store(), "Shop")
	at := time.Now().Add(-10 * 24 * time.Hour)
	if _, _, err := a.Store().IngestTelemetry(context.Background(), p.ID, store.TelemetryBatch{
		BatchID:  testutil.NewEventID(),
		Mails:    []store.NewAppMail{{UUID: testutil.NewEventID(), Environment: "production", Mailable: `App\Mail\X`, Mailer: "smtp", OccurredAt: at}},
		Commands: []store.NewCommandRun{{UUID: testutil.NewEventID(), Environment: "production", Command: "migrate", StartedAt: at}},
	}); err != nil {
		t.Fatal(err)
	}
	a.LoginAdmin()
	for path, rows := range map[string]string{"/mail": `id="table-results"`, "/commands": `id="table-results"`} {
		if !contains(a.Get(path).Body, rows) {
			t.Errorf("%s should show the older data", path)
		}
		short := a.Get(path + "?range=7d").Body
		if !contains(short, `id="range-nav"`) || contains(short, "Nothing yet") || contains(short, rows) {
			t.Errorf("%s?range=7d: an empty range must not look like a page that never had data", path)
		}
	}
	// With no data at all there is nothing to pick a range for.
	if page := a.Get("/app-notifications").Body; !contains(page, "Nothing yet") || contains(page, `id="range-nav"`) {
		t.Error("an unused page should explain itself without a range picker")
	}
}

func TestRedisListPutsTroubleFirst(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	ctx := context.Background()
	add := func(name string, used, limit int64, enabled bool, checkErr string) {
		t.Helper()
		id, err := a.Store().SaveRedisTarget(ctx, store.RedisTarget{Name: name, Endpoint: []byte("sealed"), Enabled: enabled})
		if err != nil {
			t.Fatal(err)
		}
		for _, ago := range []time.Duration{3 * time.Hour, time.Minute} {
			s := store.RedisSample{TargetID: id, SampledAt: time.Now().Add(-ago), UsedMemory: used, MaxMemory: limit, UptimeSeconds: 12 * 86_400}
			if err := a.Store().RecordRedisCheck(ctx, s, ""); err != nil {
				t.Fatal(err)
			}
		}
		if checkErr != "" {
			if err := a.Store().RecordRedisCheck(ctx, store.RedisSample{TargetID: id}, checkErr); err != nil {
				t.Fatal(err)
			}
		}
	}
	add("a-paused", 99, 100, false, "")
	add("b-calm", 10, 100, true, "")
	add("c-full", 90, 100, true, "")
	add("d-down", 10, 100, true, "Connection refused.")
	a.LoginAdmin()
	page := a.Get("/redis").Body
	last := -1
	for _, name := range []string{"d-down", "c-full", "b-calm", "a-paused"} {
		i := strings.Index(page, `">`+name+`</a>`)
		if i <= last {
			t.Errorf("%s is out of order", name)
		}
		last = i
	}
	if !contains(page, "12 days") || strings.Count(page, `class="spark"`) < 4 {
		t.Error("want whole days of uptime and a trend per server")
	}
}
