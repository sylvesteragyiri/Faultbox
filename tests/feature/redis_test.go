package feature

import (
	"bufio"
	"database/sql"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/sylvesteragyiri/faultbox/internal/app"
	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func TestRedisDashboardAddsNamedServersWithOptionalAlerts(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	page := a.Get("/redis")
	if page.StatusCode != http.StatusOK || !strings.Contains(page.Body, `href="/redis/new"`) || strings.Contains(page.Body, `name="endpoint"`) {
		t.Fatalf("Redis page: %d", page.StatusCode)
	}
	newPage := a.Get("/redis/new")
	if newPage.StatusCode != http.StatusOK || !strings.Contains(newPage.Body, "Add Redis server") ||
		!strings.Contains(newPage.Body, `action="/redis"`) || !strings.Contains(newPage.Body, `name="enabled" value="1" checked`) ||
		!strings.Contains(newPage.Body, `formaction="/redis/test"`) || !strings.Contains(newPage.Body, `hx-target="#redis-test-result"`) ||
		strings.Contains(newPage.Body, `formtarget="_blank"`) {
		t.Fatalf("new Redis page: %d", newPage.StatusCode)
	}
	// Pressing Enter submits the first submit button, so saving must come
	// before the connection test.
	if save, test := strings.Index(newPage.Body, ">Add Redis server</button>"), strings.Index(newPage.Body, `formaction="/redis/test"`); save < 0 || save > test {
		t.Fatalf("save button must precede the test button: save=%d test=%d", save, test)
	}
	post := func(name, endpoint, alerts string) testutil.Response {
		return a.PostForm("/redis", url.Values{"name": {name}, "endpoint": {endpoint}, "enabled": {"1"}, "alert_enabled": {alerts}}, a.CSRF("/redis/new"))
	}
	resp := post("Production cache", "redis://:highly-secret-password@localhost:6379/0", "1")
	if !strings.HasPrefix(resp.Request.URL.Path, "/redis/") || strings.Contains(resp.Body, "highly-secret-password") ||
		!strings.Contains(resp.Body, "Waiting for the first check") || !strings.Contains(resp.Body, `href="/redis/1/edit"`) {
		t.Fatalf("saved Redis target response URL=%s contains expected name/secret policy: %v", resp.Request.URL, resp.Body)
	}
	// The server page shows monitoring only; settings and delete live on the edit page.
	for _, unwanted := range []string{`name="endpoint"`, "Save settings", `class="card danger-zone"`, `/redis/1/delete`} {
		if strings.Contains(resp.Body, unwanted) {
			t.Errorf("server page should not contain %q", unwanted)
		}
	}
	edit := a.Get("/redis/1/edit")
	if edit.StatusCode != http.StatusOK || !strings.Contains(edit.Body, "Edit server") || !strings.Contains(edit.Body, `action="/redis/1"`) ||
		!strings.Contains(edit.Body, `value="Production cache"`) || !strings.Contains(edit.Body, `formaction="/redis/1/test"`) ||
		!strings.Contains(edit.Body, `class="card danger-zone"`) || !strings.Contains(edit.Body, `href="/redis/1">Cancel`) ||
		strings.Contains(edit.Body, "highly-secret-password") || strings.Contains(edit.Body, `formtarget="_blank"`) {
		t.Fatalf("edit page: %d", edit.StatusCode)
	}
	if missing := a.Get("/redis/9999/edit"); missing.StatusCode != http.StatusNotFound {
		t.Fatalf("editing a missing server: %d", missing.StatusCode)
	}
	if bad := a.Get("/redis/abc/edit"); bad.StatusCode != http.StatusNotFound {
		t.Fatalf("editing a non-numeric id: %d", bad.StatusCode)
	}
	resp = a.Get("/redis")
	if !strings.Contains(resp.Body, "Production cache") || !strings.Contains(resp.Body, ">Waiting</span>") {
		t.Fatal("created Redis target was not listed on the overview as waiting")
	}
	if !strings.Contains(resp.Body, `href="/redis/1" title="Production cache"`) || !strings.Contains(resp.Body, "1 waiting for a first check") {
		t.Fatal("each Redis row should link to its server's page")
	}
	resp = post("Queue cache", "redis://localhost:6379/1", "")
	if !strings.Contains(resp.Body, "Queue cache") || !strings.Contains(a.Get("/redis").Body, "Queue cache") {
		t.Fatal("second Redis target was not added and listed")
	}
	items, err := a.Store().RedisTargets(t.Context())
	if err != nil || len(items) != 2 {
		t.Fatalf("targets = %d, %v", len(items), err)
	}
	keys, err := auth.DeriveKeys([]byte(testutil.Secret))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := auth.Unseal(keys.Encryption, items[0].Endpoint)
	if err != nil || strings.Contains(string(items[0].Endpoint), "highly-secret-password") || !strings.Contains(string(plain), "highly-secret-password") {
		t.Fatalf("endpoint encryption failed: %q, %v", plain, err)
	}
}

func TestRedisOverviewShowsStatusAndMemoryUse(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	ctx := t.Context()
	st := a.Store()
	healthy, err := st.SaveRedisTarget(ctx, store.RedisTarget{Name: "Busy cache", Endpoint: []byte("sealed"), Enabled: true, AlertEnabled: true})
	if err != nil {
		t.Fatal(err)
	}
	failing, err := st.SaveRedisTarget(ctx, store.RedisTarget{Name: "Broken cache", Endpoint: []byte("sealed"), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveRedisTarget(ctx, store.RedisTarget{Name: "Paused cache", Endpoint: []byte("sealed")}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.RecordRedisCheck(ctx, store.RedisSample{TargetID: healthy, SampledAt: now, UsedMemory: 85 << 20, MaxMemory: 100 << 20, ConnectedClients: 7, KeyCount: 1200, UptimeSeconds: 3600}, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordRedisCheck(ctx, store.RedisSample{TargetID: failing}, "Redis refused the connection; check the host and port."); err != nil {
		t.Fatal(err)
	}
	body := a.Get("/redis").Body
	for _, want := range []string{
		">Healthy</span>", ">Failing</span>", ">Paused</span>",
		"85.0 MiB", "100.0 MiB", `class="warn-text">85%`, `redis-meter is-warn`, `width="85"`,
		"Redis refused the connection; check the host and port.",
		"1 failing</strong> · 1 paused", `title="Busy cache has the least room left"`, "3 servers",
		`metric-chart-value warn-text">85%`, `aria-label="Redis metrics"`, " · 85% · Busy cache",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("overview is missing %q:\n%s", want, body)
		}
	}
	// The label and the stored reason must not repeat each other.
	if strings.Contains(body, "Check failed") {
		t.Fatal("overview still shows the redundant 'Check failed' label")
	}
}

func TestRedisTargetPageShowsChartAndLastFailure(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	ctx := t.Context()
	st := a.Store()
	id, err := st.SaveRedisTarget(ctx, store.RedisTarget{Name: "Main", Endpoint: []byte("sealed"), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	path := "/redis/" + strconv.FormatInt(id, 10)
	if body := a.Get(path).Body; !strings.Contains(body, "appear after the first successful check") || strings.Contains(body, "metric-chart-card") || strings.Contains(body, "range-nav") {
		t.Fatalf("empty target page should explain the missing chart:\n%s", body)
	}
	start := time.Now().UTC().Add(-time.Hour)
	for i, used := range []int64{40, 60, 90} {
		sample := store.RedisSample{TargetID: id, SampledAt: start.Add(time.Duration(i) * 10 * time.Minute), UsedMemory: used << 20, MaxMemory: 100 << 20, ConnectedClients: 3, KeyCount: 50, UptimeSeconds: 600}
		if err := st.RecordRedisCheck(ctx, sample, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.RecordRedisCheck(ctx, store.RedisSample{TargetID: id}, "Redis did not respond in time."); err != nil {
		t.Fatal(err)
	}
	body := a.Get(path).Body
	for _, want := range []string{
		`class="chart-line chart-limit"`, "maxmemory, the dashed line", " · 90.0 MiB · 90% of 100.0 MiB", "Latest checks", "Up for 10 min",
		"Last check failed.", "Redis did not respond in time.", "The figures below are from the last successful check",
		`class="error-text">90%`, `redis-meter is-danger`, ">Failing</span>",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("target page is missing %q:\n%s", want, body)
		}
	}
}

func TestRedisOverviewSortsAndKeepsTheRange(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	ctx, st := t.Context(), a.Store()
	for _, s := range []struct {
		name string
		used int64
		ago  time.Duration
	}{{"Alpha", 10, 0}, {"Beta", 90, 0}, {"Gamma", 50, 3 * 24 * time.Hour}} {
		id, err := st.SaveRedisTarget(ctx, store.RedisTarget{Name: s.name, Endpoint: []byte("sealed"), Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RecordRedisCheck(ctx, store.RedisSample{TargetID: id, SampledAt: time.Now().Add(-s.ago), UsedMemory: s.used << 20, MaxMemory: 100 << 20}, ""); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]string{
		"/redis":                         "Beta Gamma Alpha",
		"/redis?sort=name":               "Alpha Beta Gamma",
		"/redis?sort=memory&dir=asc":     "Alpha Gamma Beta",
		"/redis?sort=nonsense&range=bad": "Beta Gamma Alpha",
	} {
		body, order := a.Get(path).Body, map[int]string{}
		var at []int
		for _, name := range []string{"Alpha", "Beta", "Gamma"} {
			i := strings.Index(body, `title="`+name+`">`)
			order[i], at = name, append(at, i)
		}
		slices.Sort(at)
		if got := order[at[0]] + " " + order[at[1]] + " " + order[at[2]]; got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
	body := a.Get("/redis?range=7d&sort=memory").Body
	for _, want := range []string{`href="/redis/1?range=7d"`, `href="/redis?range=30d&amp;sort=memory"`, `href="/redis?dir=asc&amp;range=7d&amp;sort=memory"`, "highest per 3 hours, last 7 days"} {
		if !strings.Contains(body, want) {
			t.Errorf("the 7 day list is missing %q", want)
		}
	}
	// Gamma's only check is three days old: a day shows none, a week does.
	if body := a.Get("/redis/3").Body; !strings.Contains(body, "No successful check in the last 24 hours") || !strings.Contains(body, `href="/redis/3?range=30d"`) || !strings.Contains(body, "Latest checks") {
		t.Errorf("a server without recent checks:\n%s", body)
	}
	if body := a.Get("/redis/3?range=7d").Body; !strings.Contains(body, "metric-chart-card") || !strings.Contains(body, `<a href="/redis?range=7d">Redis</a>`) {
		t.Errorf("a server over 7 days:\n%s", body)
	}
}

func TestRedisMembersCannotChangeServers(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	if _, err := a.Store().SaveRedisTarget(t.Context(), store.RedisTarget{Name: "Main", Endpoint: []byte("sealed"), Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.CreateUser(t.Context(), a.Store(), memberEmail, testutil.AdminPassword, store.RoleMember, bcrypt.MinCost); err != nil {
		t.Fatal(err)
	}
	a.Client = testutil.NewBrowser(t)
	a.Login(memberEmail, testutil.AdminPassword)
	if list := a.Get("/redis").Body; !strings.Contains(list, "Main") || strings.Contains(list, "/redis/new") || strings.Contains(list, "change its settings") {
		t.Errorf("a member's list:\n%s", list)
	}
	if server := a.Get("/redis/1").Body; !strings.Contains(server, "Main") || strings.Contains(server, "/redis/1/edit") {
		t.Errorf("a member's server page:\n%s", server)
	}
}

// Ten servers checked every five minutes for 30 days.
func TestRedisPagesAreFast(t *testing.T) {
	if testing.Short() {
		t.Skip("seeds 30 days of checks")
	}
	a := testutil.NewApp(t)
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(a.Store().Path()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), `
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 10)
		INSERT INTO redis_targets (id, name, endpoint, created_at, updated_at) SELECT i, 'redis-' || i, x'00', 0, 0 FROM n;
		WITH RECURSIVE n(i) AS (SELECT 30 * 288 UNION ALL SELECT i - 1 FROM n WHERE i > 0)
		INSERT INTO redis_samples (target_id, sampled_at, used_memory, maxmemory, connected_clients, key_count, uptime_seconds)
		SELECT t.id, unixepoch() * 1000 - i * 300000, (i % 900) * 1000000, 1000000000, i % 50, i, 100 FROM n, redis_targets t`); err != nil {
		t.Fatal(err)
	}
	a.LoginAdmin()
	for _, u := range []string{"/redis", "/redis?range=7d", "/redis?range=30d", "/redis/5", "/redis/5?range=30d"} {
		var took []time.Duration
		for range 20 {
			start := time.Now()
			if resp := a.Get(u); !strings.Contains(resp.Body, "metric-chart-card") {
				t.Fatalf("%s: no charts", u)
			}
			took = append(took, time.Since(start))
		}
		slices.Sort(took)
		t.Logf("%s: median %s, p95 %s", strings.TrimPrefix(u, "/"), took[10], took[18])
		if took[18] > 300*time.Millisecond {
			t.Errorf("%s: p95 %s, over 300 ms", u, took[18])
		}
	}
}

func TestRedisConnectionTestDoesNotSaveTarget(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	_ = a.Get("/redis/new")
	resp := a.PostForm("/redis/test", url.Values{
		"name": {"Temporary"}, "endpoint": {"http://localhost"}, "enabled": {"1"},
	}, a.CSRF("/redis/new"))
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Body, "Connection failed") ||
		!strings.Contains(resp.Body, "does not save") || !strings.Contains(resp.Body, "Enter a Redis URL such as") {
		t.Fatalf("connection test response: %d %s", resp.StatusCode, resp.Body)
	}
	targets, err := a.Store().RedisTargets(t.Context())
	if err != nil || len(targets) != 0 {
		t.Fatalf("connection test persisted a target: %+v, %v", targets, err)
	}
}

func TestRedisConnectionTestExplainsServerRefusal(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	listener := replyOnceServer(t, "-NOAUTH Authentication required.\r\n")
	_ = a.Get("/redis/new")
	resp := a.PostForm("/redis/test", url.Values{
		"name": {"Temporary"}, "endpoint": {"redis://" + listener.Addr().String()},
	}, a.CSRF("/redis/new"))
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Body, "Redis requires a password; add it to the URL.") ||
		strings.Contains(resp.Body, "Authentication required") {
		t.Fatalf("connection test should explain NOAUTH without echoing server text: %d %s", resp.StatusCode, resp.Body)
	}
}

func TestRedisDashboardRejectsInvalidEndpoint(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	_ = a.Get("/redis/new")
	resp := a.PostForm("/redis", url.Values{"name": {"Invalid name kept"}, "endpoint": {"http://:secret-value@localhost"}, "alert_enabled": {"1"}}, a.CSRF("/redis/new"))
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(resp.Body, "Redis URL") {
		t.Fatalf("invalid endpoint response: %d %s", resp.StatusCode, resp.Body)
	}
	// The form is shown again with the error inline and the safe values kept,
	// but the URL (which may hold a password) is never echoed back.
	if !strings.Contains(resp.Body, `class="alert alert-error"`) || !strings.Contains(resp.Body, `value="Invalid name kept"`) ||
		!strings.Contains(resp.Body, `name="alert_enabled" value="1" checked`) || strings.Contains(resp.Body, "secret-value") {
		t.Fatalf("invalid endpoint should re-render the form inline:\n%s", resp.Body)
	}
	if resp := a.PostForm("/redis", url.Values{"name": {"  "}, "endpoint": {"redis://localhost"}}, a.CSRF("/redis/new")); resp.StatusCode != http.StatusUnprocessableEntity ||
		!strings.Contains(resp.Body, "Server name is required") {
		t.Fatalf("empty name response: %d %s", resp.StatusCode, resp.Body)
	}
}

func TestRedisDashboardRejectsDuplicateNameAndBadEdit(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	id, err := a.Store().SaveRedisTarget(t.Context(), store.RedisTarget{Name: "Main", Endpoint: []byte("sealed"), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	resp := a.PostForm("/redis", url.Values{"name": {"Main"}, "endpoint": {"redis://localhost"}}, a.CSRF("/redis/new"))
	if resp.StatusCode != http.StatusConflict || !strings.Contains(resp.Body, "already exists") || !strings.Contains(resp.Body, "Add Redis server") {
		t.Fatalf("duplicate name response: %d %s", resp.StatusCode, resp.Body)
	}
	path := "/redis/" + strconv.FormatInt(id, 10)
	resp = a.PostForm(path, url.Values{"name": {"Renamed"}, "endpoint": {"redis://localhost:99999"}, "enabled": {"1"}}, a.CSRF(path))
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(resp.Body, "port must be between") ||
		!strings.Contains(resp.Body, `value="Renamed"`) || !strings.Contains(resp.Body, "Edit server") || strings.Contains(resp.Body, "Latest checks") {
		t.Fatalf("bad edit response: %d %s", resp.StatusCode, resp.Body)
	}
	if target, err := a.Store().RedisTarget(t.Context(), id); err != nil || target.Name != "Main" {
		t.Fatalf("bad edit changed the target: %+v, %v", target, err)
	}
	if resp := a.PostForm("/redis/9999", url.Values{"name": {"Ghost"}}, a.CSRF(path)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("editing a missing target: %d", resp.StatusCode)
	}
}

// replyOnceServer accepts one connection, reads the first RESP command, and
// writes reply.
func replyOnceServer(t *testing.T, reply string) net.Listener {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		r := bufio.NewReader(conn)
		header, err := r.ReadString('\n')
		if err != nil || !strings.HasPrefix(header, "*") {
			return
		}
		n, _ := strconv.Atoi(strings.TrimSpace(header[1:]))
		for range n * 2 {
			if _, err := r.ReadString('\n'); err != nil {
				return
			}
		}
		_, _ = conn.Write([]byte(reply))
	}()
	return listener
}
