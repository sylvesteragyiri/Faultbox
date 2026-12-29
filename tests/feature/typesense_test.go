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

func typesenseFields(name, address, key string) url.Values {
	return url.Values{"name": {name}, "address": {address}, "api_key": {key}, "enabled": {"1"}, "slow_search": {"0"}}
}

func onlyTypesense(t *testing.T, a *testutil.App) store.TypesenseStatus {
	t.Helper()
	list, err := a.Store().TypesenseStatuses(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("servers = %+v, %v", list, err)
	}
	return list[0]
}

func TestTypesenseServerFromAddToDelete(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	ts := testutil.NewFakeTypesense(t)
	a.LoginAdmin()
	mustContain(t, "empty list", a.Get("/typesense").Body, "Add a Typesense server to begin", `href="/typesense/new"`)
	form := a.Get("/typesense/new").Body
	mustContain(t, "form", form, "metrics.json:list", `data-copy="#typesense-key-command"`, `formaction="/typesense/test"`, "80%, 90%, 95%")
	// Enter submits the first button, so saving comes before the test.
	if strings.Index(form, ">Add Typesense server</button>") > strings.Index(form, `formaction="/typesense/test"`) {
		t.Error("the test button comes first")
	}

	// A test saves nothing.
	fields := typesenseFields("Search", ts.URL, testutil.TypesenseKey)
	mustContain(t, "test", a.PostForm("/typesense/test", fields, a.CSRF("/typesense/new")).Body, "Connection successful", "30.2", "8.0 GiB of 16.0 GiB")
	if list, _ := a.Store().TypesenseStatuses(t.Context()); len(list) != 0 {
		t.Fatal("the connection test saved the server")
	}

	// Saving shows the figures at once.
	fields.Set("alert_enabled", "1")
	fields.Set("memory_limit", "8192")
	fields.Set("slow_search", "50")
	page := a.PostForm("/typesense", fields, a.CSRF("/typesense/new"))
	mustContain(t, "server page", page.Body, "Typesense server saved", "Healthy", "Typesense 30.2, leader", "Alerts are on", "6.0 GiB", "75%", "24.6", "metric-chart-card")
	s := onlyTypesense(t, a)
	if g := s.Target; !g.AlertEnabled || g.MemoryLimit != 8<<30 || g.SlowSearchMs != 50 || strings.Contains(string(g.Endpoint), "hunter2") || strings.Contains(string(g.Endpoint), "127.0.0.1") {
		t.Fatalf("saved = %+v", g)
	}
	path := "/typesense/" + strconv.FormatInt(s.Target.ID, 10)
	for _, u := range []string{path, path + "/edit", "/typesense", path + "?range=30d"} {
		if resp := a.Get(u); resp.StatusCode != http.StatusOK || strings.Contains(resp.Body, "hunter2") || strings.Contains(resp.Body, ts.URL) || strings.Contains(resp.Body, "secret-collection") {
			t.Errorf("%s: %d, or it shows the login or a collection", u, resp.StatusCode)
		}
	}
	mustContain(t, "list", a.Get("/typesense").Body, "Search", "75%", "40%", "24.6", "All healthy")
	mustContain(t, "edit", a.Get(path+"/edit").Body, `value="8192"`, `value="50"`)
	mustContain(t, "test with the saved login", a.PostForm(path+"/test", typesenseFields("", "", ""), a.CSRF(path+"/edit")).Body, "Connection successful", "used the saved address and key")

	// A rename and new limits don't connect, so they work while it's down.
	ts.Requests()
	mustContain(t, "rename", a.PostForm(path, typesenseFields("Renamed", "", ""), a.CSRF(path+"/edit")).Body, "Renamed", "Typesense server saved")
	if s := onlyTypesense(t, a); len(ts.Requests()) != 0 || s.Target.MemoryLimit != 0 || s.Target.SlowSearchMs != 0 || s.Target.AlertEnabled {
		t.Fatalf("saved %+v, or it connected", s.Target)
	}

	// Unhealthy, unknown figures, then failing.
	check := func() {
		t.Helper()
		if err := a.CheckTypesense(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	ts.Answer(func(x *testutil.TypesenseAnswers) {
		x.ResourceError = "OUT_OF_DISK"
		delete(x.Metrics, "system_disk_total_bytes")
	})
	check()
	mustContain(t, "out of disk", a.Get(path).Body, "Out of disk", "refuses new and changed records", "—")
	mustContain(t, "unhealthy list", a.Get("/typesense").Body, "1 unhealthy", "Out of disk")
	ts.Answer(func(x *testutil.TypesenseAnswers) { delete(x.Keys, testutil.TypesenseKey) })
	check()
	mustContain(t, "failing server", a.Get(path).Body, "Last check failed.", "rejected the API key", "from the last successful check")
	mustContain(t, "failing list", a.Get("/typesense").Body, "1 failing", "Failing")

	mustContain(t, "delete", a.PostForm(path+"/delete", url.Values{}, a.CSRF(path+"/edit")).Body, "Typesense server and its history deleted", "Add a Typesense server to begin")
	if resp := a.Get(path); resp.StatusCode != http.StatusNotFound {
		t.Errorf("deleted server: %d", resp.StatusCode)
	}
	mustContain(t, "audit log", a.Get("/audit").Body, "Added Typesense server", "Updated Typesense server", "Deleted Typesense server")
}

func TestTypesenseKeyWithMoreRightsIsNeverSaved(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	ts := testutil.NewFakeTypesense(t)
	a.LoginAdmin()
	save := func(path, address, key string) testutil.Response {
		return a.PostForm(path, typesenseFields("Search", address, key), a.CSRF("/typesense/new"))
	}
	resp := save("/typesense", ts.URL, testutil.TypesenseAdminKey)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("status %d", resp.StatusCode)
	}
	mustContain(t, "admin key", resp.Body, "can do more than monitor", "Nothing was saved", "like the admin key", `value="Search"`)
	if strings.Contains(resp.Body, "hunter2") {
		t.Error("the key is sent back")
	}
	mustContain(t, "test", save("/typesense/test", ts.URL, testutil.TypesenseAdminKey).Body, "API key refused.", "like the admin key")
	if list, err := a.Store().TypesenseStatuses(t.Context()); err != nil || len(list) != 0 {
		t.Fatalf("saved: %+v, %v", list, err)
	}

	// Nor does it replace a good one.
	if resp := save("/typesense", ts.URL, testutil.TypesenseKey); resp.StatusCode != http.StatusOK {
		t.Fatalf("the monitoring key: %d", resp.StatusCode)
	}
	before := onlyTypesense(t, a)
	path := "/typesense/" + strconv.FormatInt(before.Target.ID, 10)
	mustContain(t, "replace", save(path, "", testutil.TypesenseAdminKey).Body, "like the admin key", "Edit server")

	// The saved key never goes to another address.
	other := testutil.NewFakeTypesense(t)
	for _, u := range []string{path, path + "/test"} {
		mustContain(t, u, save(u, other.URL, "").Body, "Enter the API key again")
	}
	if got := other.Requests(); len(got) != 0 {
		t.Errorf("the other server was asked %v", got)
	}
	if after := onlyTypesense(t, a); string(after.Target.Endpoint) != string(before.Target.Endpoint) {
		t.Error("a refused login replaced the saved one")
	}
	// A new key for the same address, and a new address with a key, are fine.
	for _, login := range [][2]string{{"", testutil.TypesenseKey}, {other.URL, testutil.TypesenseKey}} {
		mustContain(t, "new login", save(path, login[0], login[1]).Body, "Typesense server saved")
	}
	if len(other.Requests()) == 0 {
		t.Error("the new address isn't used")
	}
}

func TestTypesenseFormErrors(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	ts := testutil.NewFakeTypesense(t)
	a.LoginAdmin()
	csrf := a.CSRF("/typesense/new")
	if resp := a.PostForm("/typesense", typesenseFields("Taken", ts.URL, testutil.TypesenseKey), csrf); resp.StatusCode != http.StatusOK {
		t.Fatalf("first server: %d", resp.StatusCode)
	}
	for name, tc := range map[string]struct {
		change map[string]string
		status int
		want   string
	}{
		"no name":      {map[string]string{"name": " "}, 422, "Server name is required"},
		"no address":   {map[string]string{"address": ""}, 422, "Nothing was saved."},
		"other scheme": {map[string]string{"address": "redis://x:1"}, 422, "Nothing was saved."},
		"no key":       {map[string]string{"api_key": ""}, 422, "Nothing was saved."},
		"wrong key":    {map[string]string{"api_key": "hunter2-wrong"}, 422, "rejected the API key"},
		"memory":       {map[string]string{"memory_limit": "8 GB"}, 422, "whole number of MiB"},
		"big memory":   {map[string]string{"memory_limit": "16777217"}, 422, "whole number of MiB"},
		"slow":         {map[string]string{"slow_search": "-1"}, 422, "0 to 60000 milliseconds"},
		"name taken":   {map[string]string{"name": "Taken"}, 409, "already exists"},
	} {
		f := typesenseFields("New", ts.URL, testutil.TypesenseKey)
		for k, v := range tc.change {
			f.Set(k, v)
		}
		resp := a.PostForm("/typesense", f, csrf)
		if resp.StatusCode != tc.status || !strings.Contains(resp.Body, tc.want) || strings.Contains(resp.Body, "hunter2") {
			t.Errorf("%s: %d, want %d with %q", name, resp.StatusCode, tc.status, tc.want)
		}
	}
	onlyTypesense(t, a)
	for _, u := range []string{"/typesense/999", "/typesense/x", "/typesense/999/edit"} {
		if resp := a.Get(u); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", u, resp.StatusCode)
		}
	}
	for i := range 19 {
		if _, err := a.Store().SaveTypesenseTarget(t.Context(), store.TypesenseTarget{Name: "n" + strconv.Itoa(i), Endpoint: []byte("x")}); err != nil {
			t.Fatal(err)
		}
	}
	mustContain(t, "the 21st", a.PostForm("/typesense", typesenseFields("One more", ts.URL, testutil.TypesenseKey), csrf).Body, "at most 20 Typesense servers")
}

func TestTypesenseMembersOnlyLook(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	id, err := a.Store().SaveTypesenseTarget(t.Context(), store.TypesenseTarget{Name: "Main", Endpoint: []byte("sealed")})
	if err != nil {
		t.Fatal(err)
	}
	path := "/typesense/" + strconv.FormatInt(id, 10)
	if resp := a.Get(path); strings.Contains(resp.Body, "Main") {
		t.Fatal("shown without a login")
	}
	if _, err := app.CreateUser(t.Context(), a.Store(), "member@example.com", testutil.AdminPassword, store.RoleMember, bcrypt.MinCost); err != nil {
		t.Fatal(err)
	}
	a.Login("member@example.com", testutil.AdminPassword)
	for _, u := range []string{"/typesense", path} {
		if resp := a.Get(u); resp.StatusCode != http.StatusOK || !strings.Contains(resp.Body, "Main") || strings.Contains(resp.Body, "/edit") || strings.Contains(resp.Body, "/typesense/new") {
			t.Errorf("%s: %d, or it offers changes", u, resp.StatusCode)
		}
	}
	csrf := a.CSRF("/typesense")
	for _, u := range []string{"/typesense", "/typesense/test", path, path + "/test", path + "/delete"} {
		if resp := a.PostForm(u, typesenseFields("X", "x", "x"), csrf); resp.StatusCode != http.StatusForbidden {
			t.Errorf("POST %s: %d", u, resp.StatusCode)
		}
	}
	for _, u := range []string{"/typesense/new", path + "/edit"} {
		if resp := a.Get(u); resp.StatusCode != http.StatusForbidden {
			t.Errorf("GET %s: %d", u, resp.StatusCode)
		}
	}
}

func TestTypesenseListSortsAndKeepsTheRange(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	for i, name := range []string{"alpha", "beta", "gamma"} {
		id, err := a.Store().SaveTypesenseTarget(t.Context(), store.TypesenseTarget{Name: name, Endpoint: []byte("x"), Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		used := []int64{50, 90, 10}[i]
		if _, err := a.Store().RecordTypesenseCheck(t.Context(), id, store.TypesenseState{At: time.Now(), MemoryUsed: used, MemoryTotal: 100, DiskUsed: 1, DiskTotal: 100, SearchRate: 100 - used, SearchUs: -1}); err != nil {
			t.Fatal(err)
		}
	}
	a.LoginAdmin()
	for query, want := range map[string]string{"": "beta alpha gamma", "?sort=name": "alpha beta gamma", "?sort=searches&range=7d": "gamma alpha beta", "?sort=nonsense": "beta alpha gamma"} {
		body := a.Get("/typesense" + query).Body
		names := []string{"alpha", "beta", "gamma"}
		slices.SortFunc(names, func(x, y string) int {
			return strings.Index(body, `title="`+x+`"`) - strings.Index(body, `title="`+y+`"`)
		})
		if got := strings.Join(names, " "); got != want {
			t.Errorf("%q: %s, want %s", query, got, want)
		}
	}
	mustContain(t, "links", a.Get("/typesense?range=7d").Body, `/typesense?range=7d&amp;sort=memory`, `?range=7d"`)
}

func TestTypesenseAlertReachesTheChannels(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	ts := testutil.NewFakeTypesense(t)
	if _, err := a.Store().CreateChannel(t.Context(), store.Channel{Name: "Ops", Kind: "webhook", Config: store.ChannelConfig{URL: "http://127.0.0.1:1"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	a.LoginAdmin()
	fields := typesenseFields("Search", ts.URL, testutil.TypesenseKey)
	fields.Set("alert_enabled", "1")
	a.PostForm("/typesense", fields, a.CSRF("/typesense/new"))
	ts.Answer(func(x *testutil.TypesenseAnswers) { x.ResourceError = "OUT_OF_MEMORY" })
	for range 2 {
		if err := a.CheckTypesense(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	list := a.Get("/notifications?tab=deliveries").Body
	if n := strings.Count(list, ">Typesense Search is out of memory"); n != 1 {
		t.Errorf("listed %d times", n)
	}
	mustContain(t, "deliveries", list, `href="/typesense"`)
}

func TestTypesensePagesAreFast(t *testing.T) {
	testutil.SpeedTest(t)
	a := testutil.NewApp(t)
	for i := range 20 {
		id, err := a.Store().SaveTypesenseTarget(t.Context(), store.TypesenseTarget{Name: "ts-" + strconv.Itoa(i), Endpoint: []byte("x"), Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.Store().RecordTypesenseCheck(t.Context(), id, store.TypesenseState{At: time.Now(), Version: "30.2", MemoryUsed: 50, MemoryTotal: 100, DiskUsed: 1, DiskTotal: 100, SearchRate: 10, SearchUs: 900}); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(a.Store().Path()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	// 30 days of checks: copies of the row above, with other periods.
	if _, err := db.ExecContext(t.Context(), typesenseHistorySQL(t, db)); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM typesense_samples`).Scan(&rows); err != nil || rows < 20*30*288 {
		t.Fatalf("%d samples, %v", rows, err)
	}
	a.LoginAdmin()
	for _, u := range []string{"/typesense", "/typesense?range=7d", "/typesense?range=30d", "/typesense/5", "/typesense/5?range=30d"} {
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

// typesenseHistorySQL copies each server's only sample to every 5 minutes of
// the last 30 days.
func typesenseHistorySQL(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `SELECT name FROM pragma_table_info('typesense_samples') WHERE name NOT IN ('target_id', 'period')`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var columns []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	list := strings.Join(columns, ", ")
	return `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 30 * 288)
		INSERT INTO typesense_samples (target_id, period, ` + list + `) SELECT target_id, period - i * 300000, ` + list + ` FROM typesense_samples, n` //nolint:gosec // G202: the table's own column names
}
