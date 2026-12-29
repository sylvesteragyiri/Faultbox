package feature

import (
	"database/sql"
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
	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func postgresFields(name, endpoint string) url.Values {
	return url.Values{"name": {name}, "endpoint": {endpoint}, "enabled": {"1"}, "stuck_minutes": {"5"}, "blocked_minutes": {"1"}, "ignore_apps": {"pg_dump"}}
}

func mustContain(t *testing.T, what, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("%s: %q is missing", what, w)
		}
	}
}

func onlyPostgres(t *testing.T, a *testutil.App) store.PostgresStatus {
	t.Helper()
	list, err := a.Store().PostgresStatuses(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("servers = %+v, %v", list, err)
	}
	return list[0]
}

func TestPostgresServerFromAddToDelete(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	db := testutil.NewFakePostgres(t)
	a.LoginAdmin()
	mustContain(t, "empty list", a.Get("/postgres").Body, "Add a PostgreSQL server to begin", `href="/postgres/new"`)
	form := a.Get("/postgres/new").Body
	mustContain(t, "form", form, "GRANT pg_read_all_stats TO faultbox;", `value="pg_dump"`, `name="stuck_minutes" value="5"`, `formaction="/postgres/test"`)
	// Enter submits the first button, so saving comes before the test.
	if strings.Index(form, ">Add PostgreSQL server</button>") > strings.Index(form, `formaction="/postgres/test"`) {
		t.Error("the test button comes first")
	}

	// A test saves nothing.
	resp := a.PostForm("/postgres/test", postgresFields("Main", db.URL), a.CSRF("/postgres/new"))
	mustContain(t, "test", resp.Body, "Connection successful", "17.12", "12 of 100 (12%)", "5.0 GiB together")
	if list, _ := a.Store().PostgresStatuses(t.Context()); len(list) != 0 {
		t.Fatal("the connection test saved the server")
	}

	// Saving shows the figures at once.
	db.Answer(func(p *testutil.PostgresAnswers) {
		p.Rows["sessions"] = [][]any{
			{7, "shop", "app", "horizon", "active", true, 90_000, 95_000, 80_000, "8", "UPDATE users SET email = 'jane@example.com'"},
			{8, "shop", "admin", "<script>", "idle in transaction", false, 0, 700_000, 0, "", "LOCK TABLE users"},
		}
	})
	fields := postgresFields("Main", db.URL)
	fields.Set("alert_enabled", "1")
	page := a.PostForm("/postgres", fields, a.CSRF("/postgres/new"))
	mustContain(t, "server page", page.Body, "PostgreSQL server saved", "Healthy", "PostgreSQL 17.12, up for 2 days", "Alerts are on", "UPDATE", "waits for 8", "Blocked",
		"Idle in transaction", "11 min 40 s", "metabase", "8.0 MiB", "&lt;script&gt;", "metric-chart-card")
	if strings.Contains(page.Body, "jane@example.com") {
		t.Error("a value of a query is shown")
	}
	s := onlyPostgres(t, a)
	if !s.Target.AlertEnabled || s.Target.StuckMinutes != 5 || strings.Contains(string(s.Target.Endpoint), "hunter2") {
		t.Fatalf("saved = %+v", s.Target)
	}
	path := "/postgres/" + strconv.FormatInt(s.Target.ID, 10)
	for _, u := range []string{path, path + "/edit", "/postgres", path + "?range=30d"} {
		if resp := a.Get(u); resp.StatusCode != http.StatusOK || strings.Contains(resp.Body, "hunter2") {
			t.Errorf("%s: %d, or the URL is sent back", u, resp.StatusCode)
		}
	}
	mustContain(t, "list", a.Get("/postgres").Body, "Main", "12%", "of 100", "1.5 s", "None failing")

	// The saved URL is used for a test without a new one.
	mustContain(t, "test with the saved URL", a.PostForm(path+"/test", postgresFields("", ""), a.CSRF(path+"/edit")).Body, "Connection successful", "used the saved URL")

	// A rename and new limits don't connect, so they work while it's down.
	db.Answer(func(p *testutil.PostgresAnswers) { p.LoginError = [2]string{"57P03", "starting up"} })
	logins := db.Logins()
	fields = postgresFields("Renamed", "")
	fields.Set("stuck_minutes", "0")
	fields.Set("ignore_apps", "pg_dump, nightly")
	mustContain(t, "rename", a.PostForm(path, fields, a.CSRF(path+"/edit")).Body, "Renamed", "PostgreSQL server saved")
	if s := onlyPostgres(t, a); db.Logins() != logins || s.Target.StuckMinutes != 0 || s.Target.IgnoreApps != "pg_dump, nightly" || s.Target.AlertEnabled {
		t.Fatalf("%d logins, saved %+v", db.Logins()-logins, s.Target)
	}
	if err := a.CheckPostgres(t.Context()); err != nil {
		t.Fatal(err)
	}
	mustContain(t, "failing server", a.Get(path).Body, "Last check failed.", "starting up or shutting down", "from the last successful check", "UPDATE")
	mustContain(t, "failing list", a.Get("/postgres").Body, "1 failing", "Failing")

	mustContain(t, "delete", a.PostForm(path+"/delete", url.Values{}, a.CSRF(path+"/edit")).Body, "PostgreSQL server and its history deleted", "Add a PostgreSQL server to begin")
	if resp := a.Get(path); resp.StatusCode != http.StatusNotFound {
		t.Errorf("deleted server: %d", resp.StatusCode)
	}
	mustContain(t, "audit log", a.Get("/audit").Body, "Added PostgreSQL server", "Updated PostgreSQL server", "Deleted PostgreSQL server")
}

func TestPostgresUserWithMoreRightsIsNeverSaved(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	db := testutil.NewFakePostgres(t)
	a.LoginAdmin()
	save := func(path string) testutil.Response {
		return a.PostForm(path, postgresFields("Main", db.URL), a.CSRF("/postgres/new"))
	}
	db.Answer(func(p *testutil.PostgresAnswers) { p.Rows["roles"] = [][]any{{"superuser", ""}, {"owns", ""}} })
	resp := save("/postgres")
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("status %d", resp.StatusCode)
	}
	mustContain(t, "superuser", resp.Body, "can do more than monitor", "Nothing was saved", "It is a superuser.", "Create a separate user for Faultbox", `value="Main"`)
	if strings.Contains(resp.Body, "hunter2") {
		t.Error("the URL is sent back")
	}
	mustContain(t, "test", save("/postgres/test").Body, "User refused.", "It is a superuser.")

	// What everyone may do comes with the SQL to end it.
	db.Answer(func(p *testutil.PostgresAnswers) {
		p.Rows["roles"] = nil
		p.Rows["tables"] = [][]any{{"create_table", "public"}, {"table", "public.invoices"}}
	})
	mustContain(t, "public rights", save("/postgres").Body, "It can create tables in the schema public.", "It can read or change the table public.invoices.",
		"REVOKE CREATE ON SCHEMA &#34;public&#34; FROM PUBLIC;", "REVOKE ALL ON &#34;public&#34;.&#34;invoices&#34; FROM PUBLIC;")
	if list, err := a.Store().PostgresStatuses(t.Context()); err != nil || len(list) != 0 {
		t.Fatalf("saved: %+v, %v", list, err)
	}

	// Nor does it replace a good URL.
	db.Answer(func(p *testutil.PostgresAnswers) { p.Rows["tables"] = nil })
	if resp := save("/postgres"); resp.StatusCode != http.StatusOK {
		t.Fatalf("a monitoring user: %d", resp.StatusCode)
	}
	before := onlyPostgres(t, a)
	db.Answer(func(p *testutil.PostgresAnswers) { p.Rows["roles"] = [][]any{{"member", "app_owner"}} })
	resp = save("/postgres/" + strconv.FormatInt(before.Target.ID, 10))
	mustContain(t, "replace", resp.Body, "It belongs to the role app_owner.", "Edit server")
	if after := onlyPostgres(t, a); string(after.Target.Endpoint) != string(before.Target.Endpoint) {
		t.Error("a refused URL replaced the saved one")
	}
}

func TestPostgresFormErrors(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	db := testutil.NewFakePostgres(t)
	a.LoginAdmin()
	csrf := a.CSRF("/postgres/new")
	if resp := a.PostForm("/postgres", postgresFields("Taken", db.URL), csrf); resp.StatusCode != http.StatusOK {
		t.Fatalf("first server: %d", resp.StatusCode)
	}
	down := testutil.NewFakePostgres(t)
	down.Answer(func(p *testutil.PostgresAnswers) { p.LoginError = [2]string{"28P01", "no"} })
	for name, tc := range map[string]struct {
		change map[string]string
		status int
		want   string
	}{
		"no name":        {map[string]string{"name": " "}, 422, "Server name is required"},
		"no URL":         {map[string]string{"endpoint": ""}, 422, "PostgreSQL URL is required"},
		"other URL":      {map[string]string{"endpoint": "redis://u:hunter2@x"}, 422, "Enter a PostgreSQL URL such as"},
		"setting":        {map[string]string{"endpoint": db.URL + "&options=x"}, 422, "one setting: sslmode"},
		"wrong password": {map[string]string{"endpoint": down.URL}, 422, "rejected the user or password. Nothing was saved."},
		"minutes":        {map[string]string{"stuck_minutes": "soon"}, 422, "open transactions must be 0 to 1440"},
		"too many":       {map[string]string{"blocked_minutes": "1441"}, 422, "blocked queries must be 0 to 1440"},
		"ignore":         {map[string]string{"ignore_apps": strings.Repeat("x", 301)}, 422, "at most 300 characters"},
		"name taken":     {map[string]string{"name": "Taken"}, 409, "already exists"},
	} {
		f := postgresFields("New", db.URL)
		for k, v := range tc.change {
			f.Set(k, v)
		}
		resp := a.PostForm("/postgres", f, csrf)
		if resp.StatusCode != tc.status || !strings.Contains(resp.Body, tc.want) || strings.Contains(resp.Body, "hunter2") {
			t.Errorf("%s: %d, want %d with %q", name, resp.StatusCode, tc.status, tc.want)
		}
	}
	onlyPostgres(t, a)
	for _, u := range []string{"/postgres/999", "/postgres/x", "/postgres/999/edit"} {
		if resp := a.Get(u); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", u, resp.StatusCode)
		}
	}
	for i := range 19 {
		if _, err := a.Store().SavePostgresTarget(t.Context(), store.PostgresTarget{Name: "n" + strconv.Itoa(i), Endpoint: []byte("x")}); err != nil {
			t.Fatal(err)
		}
	}
	mustContain(t, "the 21st", a.PostForm("/postgres", postgresFields("One more", db.URL), csrf).Body, "at most 20 PostgreSQL servers")
}

func TestPostgresMembersOnlyLook(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	id, err := a.Store().SavePostgresTarget(t.Context(), store.PostgresTarget{Name: "Main", Endpoint: []byte("sealed")})
	if err != nil {
		t.Fatal(err)
	}
	path := "/postgres/" + strconv.FormatInt(id, 10)
	if resp := a.Get(path); strings.Contains(resp.Body, "Main") {
		t.Fatal("shown without a login")
	}
	if _, err := app.CreateUser(t.Context(), a.Store(), "member@example.com", testutil.AdminPassword, store.RoleMember, bcrypt.MinCost); err != nil {
		t.Fatal(err)
	}
	a.Login("member@example.com", testutil.AdminPassword)
	for _, u := range []string{"/postgres", path} {
		if resp := a.Get(u); resp.StatusCode != http.StatusOK || !strings.Contains(resp.Body, "Main") || strings.Contains(resp.Body, "/edit") || strings.Contains(resp.Body, "/postgres/new") {
			t.Errorf("%s: %d, or it offers changes", u, resp.StatusCode)
		}
	}
	csrf := a.CSRF("/postgres")
	for _, u := range []string{"/postgres", "/postgres/test", path, path + "/test", path + "/delete"} {
		if resp := a.PostForm(u, postgresFields("X", "x"), csrf); resp.StatusCode != http.StatusForbidden {
			t.Errorf("POST %s: %d", u, resp.StatusCode)
		}
	}
	for _, u := range []string{"/postgres/new", path + "/edit"} {
		if resp := a.Get(u); resp.StatusCode != http.StatusForbidden {
			t.Errorf("GET %s: %d", u, resp.StatusCode)
		}
	}
}

func TestPostgresListSortsAndKeepsTheRange(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	for i, name := range []string{"alpha", "beta", "gamma"} {
		id, err := a.Store().SavePostgresTarget(t.Context(), store.PostgresTarget{Name: name, Endpoint: []byte("x"), Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		used := []int64{50, 90, 10}[i]
		if err := a.Store().RecordPostgresCheck(t.Context(), store.PostgresCheck{TargetID: id, State: store.PostgresState{
			At: time.Now(), StartedAt: time.Now().Add(-time.Hour), Connections: used, MaxConnections: 100, SizeBytes: 100 - used,
		}, Sizes: []store.PostgresSize{{Database: "shop", Bytes: 100 - used}}}); err != nil {
			t.Fatal(err)
		}
	}
	a.LoginAdmin()
	for query, want := range map[string]string{"": "beta alpha gamma", "?sort=name": "alpha beta gamma", "?sort=size&range=7d": "gamma alpha beta", "?sort=nonsense": "beta alpha gamma"} {
		body := a.Get("/postgres" + query).Body
		names := []string{"alpha", "beta", "gamma"}
		slices.SortFunc(names, func(x, y string) int {
			return strings.Index(body, `title="`+x+`"`) - strings.Index(body, `title="`+y+`"`)
		})
		if got := strings.Join(names, " "); got != want {
			t.Errorf("%q: %s, want %s", query, got, want)
		}
	}
	mustContain(t, "links", a.Get("/postgres?range=7d").Body, `/postgres?range=7d&amp;sort=size`, `?range=7d"`)
}

func TestPostgresAlertReachesTheChannels(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	db := testutil.NewFakePostgres(t)
	if _, err := a.Store().CreateChannel(t.Context(), store.Channel{Name: "Ops", Kind: "webhook", Config: store.ChannelConfig{URL: "http://127.0.0.1:1"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	a.LoginAdmin()
	fields := postgresFields("Main", db.URL)
	fields.Set("alert_enabled", "1")
	a.PostForm("/postgres", fields, a.CSRF("/postgres/new"))
	db.Answer(func(p *testutil.PostgresAnswers) { p.Rows["activity"] = [][]any{{95, 2, 9, 1, 0, 0, 0}} })
	for range 2 {
		if err := a.CheckPostgres(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	list := a.Get("/notifications?tab=deliveries").Body
	const subject = "PostgreSQL Main is running out of connections: 95 of 100 in use (95%)"
	if n := strings.Count(list, ">"+subject); n != 1 {
		t.Errorf("listed %d times", n)
	}
	mustContain(t, "deliveries", list, `href="/postgres"`)
}

func TestPostgresPagesAreFast(t *testing.T) {
	testutil.SpeedTest(t)
	a := testutil.NewApp(t)
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(a.Store().Path()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	// 20 servers with 30 days of checks, and 100 databases each.
	if _, err := db.ExecContext(t.Context(), `
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 20)
		INSERT INTO postgres_targets (id, name, endpoint, enabled, created_at, updated_at, last_checked_at, succeeded_at, max_connections, connections)
		SELECT i, 'pg-' || i, x'00', 1, 0, 0, unixepoch() * 1000, unixepoch() * 1000, 100, i FROM n;
		WITH RECURSIVE n(i) AS (SELECT 30 * 288 UNION ALL SELECT i - 1 FROM n WHERE i > 0)
		INSERT INTO postgres_samples (target_id, period, checks, connections, active, idle, idle_in_transaction, max_connections, longest_query_ms,
			longest_transaction_ms, blocked, size_bytes, covered_ms, commits, rollbacks, blocks_hit, blocks_read, temp_bytes, deadlocks)
		SELECT t.id, (unixepoch() / 300 - i) * 300000, 5, i % 90, 2, 3, 1, 100, i, i * 2, 0, 1000000000 + i, 300000, i, 1, i * 50, i, 0, 0 FROM n, postgres_targets t;
		WITH RECURSIVE d(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM d WHERE i < 30), n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 100)
		INSERT INTO postgres_database_sizes (target_id, day, database, size_bytes)
		SELECT t.id, unixepoch() / 86400 - d.i, 'db' || n.i, n.i * 1000000 FROM d, n, postgres_targets t`); err != nil {
		t.Fatal(err)
	}
	a.LoginAdmin()
	for _, u := range []string{"/postgres", "/postgres?range=7d", "/postgres?range=30d", "/postgres/5", "/postgres/5?range=30d"} {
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
