package feature

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

const telemetryPath = "/api/v1/telemetry"

func mailItem(mailable, mailer, status string, recipients int) map[string]any {
	m := map[string]any{
		"id": testutil.NewEventID(), "timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"mailable": mailable, "mailer": mailer, "recipients": recipients, "status": status,
	}
	if status == "failed" {
		m["error"] = map[string]any{"type": `Symfony\Component\Mailer\Exception\TransportException`, "message": "Expected response code 250 but got 550"}
	}
	return m
}

func commandItem(command string, exit int, ms int64, errMsg string) map[string]any {
	c := map[string]any{
		"id": testutil.NewEventID(), "timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"command": command, "exit_code": exit, "duration_ms": ms,
	}
	if errMsg != "" {
		c["error"] = map[string]any{"type": `Illuminate\Database\QueryException`, "message": errMsg}
	}
	return c
}

func telemetryBatch(env string, notifications, mails, commands []map[string]any) map[string]any {
	b := map[string]any{"batch_id": testutil.NewEventID(), "environment": env, "release": "1.4.2"}
	if notifications != nil {
		b["notifications"] = notifications
	}
	if mails != nil {
		b["mails"] = mails
	}
	if commands != nil {
		b["commands"] = commands
	}
	return b
}

func TestTelemetryMailAndCommands(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")

	b := telemetryBatch("production",
		[]map[string]any{notification(`App\Notifications\InvoicePaid`, "mail", "sent")},
		[]map[string]any{
			mailItem(`App\Mail\Auth\EmailOTP`, "smtp", "sent", 1),
			mailItem(`App\Mail\Auth\EmailOTP`, "smtp", "sent", 1),
			mailItem(`App\Mail\Auth\EmailOTP`, "smtp", "failed", 1),
			mailItem("", "log", "sent", 3), // Mail::raw
		},
		[]map[string]any{
			commandItem("app:sync-orders", 0, 1200, ""),
			commandItem("app:sync-orders", 0, 800, ""),
			commandItem("migrate", 1, 340, "SQLSTATE[42S01]: Base table or view already exists"),
		},
	)
	resp := a.Post(telemetryPath, key, testutil.MustJSON(t, b))
	if resp.StatusCode != http.StatusAccepted || !contains(resp.Body, `"count":8`) {
		t.Fatalf("accept: %d %s", resp.StatusCode, resp.Body)
	}
	if again := a.Post(telemetryPath, key, testutil.MustJSON(t, b)); !contains(again.Body, `"status":"duplicate"`) {
		t.Fatalf("retry: %s", again.Body)
	}
	a.LoginAdmin()

	mail := a.Get("/mail").Body
	for _, want := range []string{
		"<h1>Mail</h1>", "EmailOTP", `App\Mail\Auth`, ">smtp<", ">log<", "Raw mail", "Mail::raw or a closure",
		"Expected response code 250 but got 550", "1 recipient ", "25%", // 1 failure of 4 attempts
		`href="/mail" aria-current="page"`,
	} {
		if !contains(mail, want) {
			t.Errorf("mail page is missing %q", want)
		}
	}
	if !contains(mail, `Sent</span><strong class="metric-chart-value">3</strong>`) || !contains(mail, `Failed</span><strong class="metric-chart-value">1</strong>`) {
		t.Error("mail: want 3 sent and 1 failed, counted once despite the retry")
	}
	if contains(mail, "InvoicePaid") {
		t.Error("notification mail belongs under App notifications, not Mail")
	}

	cmds := a.Get("/commands").Body
	for _, want := range []string{
		"<h1>Commands</h1>", "app:sync-orders", "migrate", "exit 1", "exit 0",
		"Base table or view already exists", "Why commands failed",
		"1 s", "340 ms", // average 1,000 ms for sync-orders; migrate took 340 ms
		`href="/commands" aria-current="page"`,
	} {
		if !contains(cmds, want) {
			t.Errorf("commands page is missing %q", want)
		}
	}
	if strings.Index(cmds, "migrate") > strings.Index(cmds, "app:sync-orders") {
		t.Error("the failing command should come first")
	}
	failed := a.Get("/commands?runs=failed").Body
	if !contains(failed, "Recent failed runs") || contains(failed, `<span class="row-text">app:sync-orders</span>`) || !contains(failed, `<span class="row-text">migrate</span>`) {
		t.Error("the failed-runs list should show migrate only")
	}
	all := a.Get("/commands?runs=all").Body
	if strings.Count(all, `<span class="row-text">app:sync-orders</span>`) != 2 {
		t.Error("the all-runs list should show both sync-orders runs")
	}
}

func cacheItem(storeName, key string, hits, misses, writes, deletes, failures int64) map[string]any {
	return map[string]any{
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "store": storeName, "key": key,
		"hits": hits, "misses": misses, "writes": writes, "deletes": deletes, "failures": failures,
	}
}

func cacheBatch(env string, items ...map[string]any) map[string]any {
	b := telemetryBatch(env, nil, nil, nil)
	b["cache"] = items
	return b
}

func TestTelemetryCache(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")

	first := cacheBatch("production",
		cacheItem("redis", "users:*:profile", 90, 10, 10, 0, 0),
		cacheItem("redis", "settings", 5, 45, 45, 0, 0),
		cacheItem("file", "reports:*", 0, 0, 3, 2, 1),
	)
	resp := a.Post(telemetryPath, key, testutil.MustJSON(t, first))
	if resp.StatusCode != http.StatusAccepted || !contains(resp.Body, `"count":3`) {
		t.Fatalf("accept: %d %s", resp.StatusCode, resp.Body)
	}
	a.Post(telemetryPath, key, testutil.MustJSON(t, first)) // a retry: counted once
	// A later flush adds to the same pattern.
	a.Post(telemetryPath, key, testutil.MustJSON(t, cacheBatch("production", cacheItem("redis", "users:*:profile", 10, 0, 0, 0, 0))))
	a.LoginAdmin()

	page := a.Get("/cache").Body
	// users:*:profile: 100 hits, 10 misses → 90.9%; settings: 5 of 50 → 10%;
	// overall 105 of 160 → 65.6%.
	for _, want := range []string{
		"<h1>Cache</h1>", "users:*:profile", "settings", "reports:*", ">redis<", ">file<", "3 key patterns", "2 stores",
		"90.9%", `<strong class="warn-text">10%</strong>`, "65.6%",
		`href="/cache" aria-current="page"`,
	} {
		if !contains(page, want) {
			t.Errorf("cache page is missing %q", want)
		}
	}
	row := func(body, key string) int {
		i := strings.Index(body, `title="`+key+`">`+key+`</span>`)
		if i < 0 {
			t.Fatalf("no row for %s", key)
		}
		return i
	}
	if row(page, "reports:*") > row(page, "users:*:profile") || row(page, "users:*:profile") > row(page, "settings") {
		t.Error("failed writes should come first, then the busiest pattern")
	}
	if low := a.Get("/cache?sort=hit_rate").Body; row(low, "settings") > row(low, "users:*:profile") || row(low, "reports:*") < row(low, "users:*:profile") {
		t.Error("sorted by hit rate, the lowest should come first and patterns never read last")
	}
	if misses := a.Get("/cache?sort=misses").Body; row(misses, "settings") > row(misses, "users:*:profile") {
		t.Error("sorted by misses, settings should come first")
	}
	// A store narrows the patterns to its own, and lets go of them again.
	if !contains(page, `href="/cache?store=file#table"`) {
		t.Error("a store should link to its patterns")
	}
	// Not a search: users:*:profile has "file" in it but is in redis.
	if one := a.Get("/cache?store=file").Body; !contains(one, "1 key pattern in file<") || !contains(one, `href="/cache#table" title="Show the patterns of every store" aria-current="true">file</a>`) ||
		!contains(one, `<input type="hidden" name="store" value="file">`) {
		t.Error("the selected store should be marked, kept by the search and let go of when selected again")
	}
	if all := a.Get("/cache?store=nope").Body; !contains(all, "3 key patterns<") {
		t.Error("an unknown store should be ignored")
	}
}

func TestTelemetryCacheCapsKeyPatterns(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	// An app that leaks IDs into its keys: past the daily cap, new patterns
	// are counted under (other) instead of growing the table.
	for batch := 0; batch < 3; batch++ {
		var items []map[string]any
		for i := 0; i < 400; i++ {
			items = append(items, cacheItem("redis", fmt.Sprintf("leak:%d", batch*400+i), 1, 0, 0, 0, 0))
		}
		if resp := a.Post(telemetryPath, key, testutil.MustJSON(t, cacheBatch("production", items...))); resp.StatusCode != http.StatusAccepted {
			t.Fatalf("batch %d: %d %s", batch, resp.StatusCode, resp.Body)
		}
	}
	a.LoginAdmin()
	page := a.Get("/cache").Body
	if !contains(page, "(other)") || !contains(page, "new patterns past the daily limit") {
		t.Error("patterns past the cap should be counted under (other)")
	}
	if !contains(page, "1001 key patterns") || !contains(page, "The first 100 of 1001 patterns") {
		t.Errorf("want the cap plus (other) as distinct patterns")
	}
	if !contains(page, `<strong class="metric-chart-value">100%</strong>`) {
		t.Error("every read was a hit, (other) included")
	}
	if contains(page, `id="store-list"`) {
		t.Error("a single store's totals are the page's: it needs no table")
	}
}

func TestTelemetryValidation(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")

	noExit := commandItem("migrate", 0, 10, "")
	delete(noExit, "exit_code")
	cases := []struct {
		name  string
		body  map[string]any
		field string
	}{
		{"empty batch", telemetryBatch("production", nil, nil, nil), "notifications"},
		{"command without exit code", telemetryBatch("production", nil, nil, []map[string]any{noExit}), "commands[0].exit_code"},
		{"bad command name", telemetryBatch("production", nil, nil, []map[string]any{commandItem("rm -rf /", 0, 1, "")}), "commands[0].command"},
		{"negative duration", telemetryBatch("production", nil, nil, []map[string]any{commandItem("migrate", 0, -5, "")}), "commands[0].duration_ms"},
		{"negative recipients", telemetryBatch("production", nil, []map[string]any{mailItem(`App\Mail\X`, "smtp", "sent", -1)}, nil), "mails[0].recipients"},
		{"bad mail status", telemetryBatch("production", nil, []map[string]any{mailItem(`App\Mail\X`, "smtp", "queued", 1)}, nil), "mails[0].status"},
		{"negative cache count", cacheBatch("production", cacheItem("redis", "users:*", -1, 0, 0, 0, 0)), "cache[0].hits"},
		{"empty cache key", cacheBatch("production", cacheItem("redis", "", 1, 0, 0, 0, 0)), "cache[0].key"},
		{"bad cache store", cacheBatch("production", cacheItem("my store", "users:*", 1, 0, 0, 0, 0)), "cache[0].store"},
	}
	for _, c := range cases {
		resp := a.Post(telemetryPath, key, testutil.MustJSON(t, c.body))
		if resp.StatusCode != http.StatusUnprocessableEntity || !contains(resp.Body, fmt.Sprintf(`"field":"%s"`, c.field)) {
			t.Errorf("%s: %d %s", c.name, resp.StatusCode, resp.Body)
		}
	}
}

func TestTelemetryPagesFollowTheScope(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	shop, shopKey := testutil.NewProjectKey(t, a.Store(), "Shop")
	_, adminKey := testutil.NewProjectKey(t, a.Store(), "Admin")
	a.Post(telemetryPath, shopKey, testutil.MustJSON(t, telemetryBatch("production", nil,
		[]map[string]any{mailItem(`App\Mail\ShopReceipt`, "smtp", "sent", 1)},
		[]map[string]any{commandItem("shop:reindex", 0, 50, "")})))
	a.Post(telemetryPath, adminKey, testutil.MustJSON(t, telemetryBatch("production", nil,
		[]map[string]any{mailItem(`App\Mail\AdminDigest`, "smtp", "sent", 1)},
		[]map[string]any{commandItem("admin:report", 0, 50, "")})))
	a.LoginAdmin()
	setScope(t, a, shop.ID, "", "/mail")

	if mail := a.Get("/mail").Body; !contains(mail, "ShopReceipt") || contains(mail, "AdminDigest") {
		t.Error("mail should follow the scoped project")
	}
	if cmds := a.Get("/commands").Body; !contains(cmds, "shop:reindex") || contains(cmds, "admin:report") {
		t.Error("commands should follow the scoped project")
	}
	a.Post(telemetryPath, shopKey, testutil.MustJSON(t, cacheBatch("production", cacheItem("redis", "shop:cart:*", 1, 0, 0, 0, 0))))
	a.Post(telemetryPath, adminKey, testutil.MustJSON(t, cacheBatch("production", cacheItem("redis", "admin:stats", 1, 0, 0, 0, 0))))
	if c := a.Get("/cache").Body; !contains(c, "shop:cart:*") || contains(c, "admin:stats") {
		t.Error("cache should follow the scoped project")
	}
}
