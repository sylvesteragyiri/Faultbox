package integration

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/migrations"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// openStoreWithDB opens a fresh store and a second connection to its file,
// to look at the stored rows.
func openStoreWithDB(t *testing.T) (*store.Store, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "faultbox.db")
	st, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		_ = st.Close()
	})
	return st, db
}

// rows returns every row of a query as "a|b|c".
func rows(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	res, err := db.QueryContext(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer func() { _ = res.Close() }()
	cols, err := res.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for res.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := res.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(vals))
		for i, v := range vals {
			parts[i] = fmt.Sprint(v)
		}
		out = append(out, strings.Join(parts, "|"))
	}
	if err := res.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// outgoingCount is n successful calls of ms each.
func outgoingCount(host string, n, ms int64, at time.Time) store.NewOutgoingCount {
	c := store.NewOutgoingCount{Environment: "production", Host: host, OK: n, TotalMs: n * ms, MaxMs: ms, At: at}
	c.Buckets[3] = n
	return c
}

func outgoingCall(host, outcome string, at time.Time) store.NewOutgoingSample {
	s := store.NewOutgoingSample{Environment: "production", Method: "GET", Host: host, Path: "/v1/orders", Outcome: outcome, DurationMs: 1500, At: at}
	if outcome == store.OutgoingOK {
		status := 200
		s.Status = &status
	}
	return s
}

func ingestCalls(t *testing.T, st *store.Store, projectID int64, b store.TelemetryBatch) {
	t.Helper()
	b.BatchID = testutil.NewEventID()
	if _, _, err := st.IngestTelemetry(context.Background(), projectID, b); err != nil {
		t.Fatalf("ingest outgoing calls: %v", err)
	}
}

func TestOutgoingCallsAreTotalled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, db := openStoreWithDB(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	billing, _ := testutil.NewProjectKey(t, st, "Billing")
	period := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour) // noon yesterday

	failed := outgoingCount("api.example.com", 0, 0, period.Add(4*time.Minute))
	failed.ServerError, failed.TimedOut, failed.ConnectionFailed, failed.ClientError, failed.RateLimited = 1, 2, 3, 4, 5
	failed.TotalMs, failed.MaxMs = 9000, 2000
	failed.Buckets[7] = 15
	sample := outgoingCall("api.example.com", store.OutgoingTimedOut, period)
	sample.CorrelationID, sample.Release = "req-42", "1.2"
	batch := store.TelemetryBatch{
		BatchID: testutil.NewEventID(),
		Outgoing: []store.NewOutgoingCount{
			outgoingCount("api.example.com", 2, 80, period),
			failed, // the same 5 minutes
			outgoingCount("api.example.com", 1, 90, period.Add(5*time.Minute)), // the next ones
			outgoingCount("maps.example.com", 7, 60, period),
		},
		OutgoingSamples: []store.NewOutgoingSample{sample},
	}
	for i, want := range []bool{false, true} { // a retried post counts once
		if dup, _, err := st.IngestTelemetry(ctx, shop.ID, batch); err != nil || dup != want {
			t.Fatalf("post %d: dup=%v err=%v", i+1, dup, err)
		}
	}
	// A later batch adds to the same rows; another project has its own.
	ingestCalls(t, st, shop.ID, store.TelemetryBatch{Outgoing: []store.NewOutgoingCount{outgoingCount("api.example.com", 10, 95, period.Add(time.Minute))}})
	ingestCalls(t, st, billing.ID, store.TelemetryBatch{Outgoing: []store.NewOutgoingCount{outgoingCount("api.example.com", 1, 10, period)}})

	const cols = `calls, ok, client_error, rate_limited, server_error, timed_out, connection_failed, total_ms, max_ms, d3, d7`
	p := period.UnixMilli()
	next := p + store.OutgoingPeriod.Milliseconds()
	got := rows(t, db, `SELECT period, host, `+cols+` FROM app_outgoing_counts WHERE project_id = ? ORDER BY period, host`, shop.ID)
	want := []string{
		fmt.Sprintf("%d|api.example.com|27|12|4|5|1|2|3|10110|2000|12|15", p),
		fmt.Sprintf("%d|maps.example.com|7|7|0|0|0|0|0|420|60|7|0", p),
		fmt.Sprintf("%d|api.example.com|1|1|0|0|0|0|0|90|90|1|0", next),
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("5-minute totals:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	got = rows(t, db, `SELECT day, host, `+cols+` FROM app_outgoing_daily_counts WHERE project_id = ? ORDER BY host`, shop.ID)
	day := p / (24 * time.Hour).Milliseconds()
	want = []string{
		fmt.Sprintf("%d|api.example.com|28|13|4|5|1|2|3|10200|2000|13|15", day),
		fmt.Sprintf("%d|maps.example.com|7|7|0|0|0|0|0|420|60|7|0", day),
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("daily totals:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Every call was between noon and one, so the hour holds what the day does.
	got = rows(t, db, `SELECT hour, host, `+cols+` FROM app_outgoing_hourly_counts WHERE project_id = ? ORDER BY host`, shop.ID)
	want = []string{
		fmt.Sprintf("%d|api.example.com|28|13|4|5|1|2|3|10200|2000|13|15", p),
		fmt.Sprintf("%d|maps.example.com|7|7|0|0|0|0|0|420|60|7|0", p),
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("hourly totals:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := rows(t, db, `SELECT calls FROM app_outgoing_daily_counts WHERE project_id = ?`, billing.ID); len(got) != 1 || got[0] != "1" {
		t.Errorf("the other project's totals = %v", got)
	}
	got = rows(t, db, `SELECT environment, release, method, host, path, status, outcome, failed, duration_ms, correlation_id, occurred_at FROM app_outgoing_samples`)
	if want := fmt.Sprintf("production|1.2|GET|api.example.com|/v1/orders|<nil>|timed_out|1|1500|req-42|%d", p); len(got) != 1 || got[0] != want {
		t.Errorf("samples = %v, want %s", got, want)
	}
}

func TestOutgoingHostsAndSamplesAreCappedPerDay(t *testing.T) {
	t.Parallel()
	st, db := openStoreWithDB(t)
	p, _ := testutil.NewProjectKey(t, st, "Webhooks")
	noon := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)

	var counts []store.NewOutgoingCount
	for i := range store.OutgoingHostCap {
		counts = append(counts, outgoingCount(fmt.Sprintf("shop%d.example.com", i), 1, 5, noon))
	}
	ingestCalls(t, st, p.ID, store.TelemetryBatch{Outgoing: counts})
	// Past the cap: new hosts go to (other), known ones still count under
	// themselves, and the next day starts afresh.
	ingestCalls(t, st, p.ID, store.TelemetryBatch{
		Outgoing: []store.NewOutgoingCount{
			outgoingCount("new1.example.com", 1, 5, noon), outgoingCount("new2.example.com", 2, 5, noon),
			outgoingCount("shop7.example.com", 4, 5, noon), outgoingCount("new1.example.com", 1, 5, noon.Add(-24*time.Hour)),
		},
		OutgoingSamples: []store.NewOutgoingSample{outgoingCall("new1.example.com", store.OutgoingTimedOut, noon)},
	})
	day := noon.UnixMilli() / (24 * time.Hour).Milliseconds()
	got := rows(t, db, `SELECT host, calls FROM app_outgoing_daily_counts WHERE day = ? AND host IN ('(other)', 'shop7.example.com', 'new1.example.com') ORDER BY host`, day)
	if strings.Join(got, " ") != "(other)|3 shop7.example.com|5" {
		t.Errorf("past the host cap: %v", got)
	}
	if got := rows(t, db, `SELECT host FROM app_outgoing_daily_counts WHERE day = ?`, day-1); len(got) != 1 || got[0] != "new1.example.com" {
		t.Errorf("another day has its own cap: %v", got)
	}
	if got := rows(t, db, `SELECT DISTINCT host FROM app_outgoing_samples`); len(got) != 1 || got[0] != store.OutgoingOtherHost {
		t.Errorf("samples follow the host cap: %v", got)
	}

	// Samples: each kind has its own cap, across batches.
	for range 3 {
		var samples []store.NewOutgoingSample
		for range 50 {
			samples = append(samples, outgoingCall("shop1.example.com", store.OutgoingOK, noon), outgoingCall("shop1.example.com", store.OutgoingServerError, noon))
		}
		ingestCalls(t, st, p.ID, store.TelemetryBatch{OutgoingSamples: samples})
	}
	got = rows(t, db, `SELECT failed, COUNT(*) FROM app_outgoing_samples WHERE host = 'shop1.example.com' GROUP BY failed ORDER BY failed`)
	if want := fmt.Sprintf("0|%d 1|%[1]d", store.OutgoingSampleCap); strings.Join(got, " ") != want {
		t.Errorf("samples kept = %v, want %s", got, want)
	}
}

func TestSweepDeletesExpiredOutgoingCalls(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, db := openStoreWithDB(t)
	p, _ := testutil.NewProjectKey(t, st, "Shop")
	now := time.Now().UTC()
	policy := store.Retention{ShortHours: 48, IssueDays: 30}
	for _, ago := range []time.Duration{time.Hour, 72 * time.Hour, 40 * 24 * time.Hour} {
		at := now.Add(-ago)
		ingestCalls(t, st, p.ID, store.TelemetryBatch{
			Outgoing: []store.NewOutgoingCount{outgoingCount("a.example.com", 1, 5, at), outgoingCount("b.example.com", 1, 5, at)},
			OutgoingSamples: []store.NewOutgoingSample{
				outgoingCall("a.example.com", store.OutgoingOK, at), outgoingCall("a.example.com", store.OutgoingTimedOut, at),
			},
		})
	}

	impact, err := st.RetentionImpact(ctx, policy)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, c := range impact {
		got[c.Label] = c.Rows
	}
	for label, n := range map[string]int64{"Outgoing calls per 5 minutes": 4, "Outgoing calls per hour": 4, "Slow outgoing calls": 2, "Failed outgoing calls": 1, "Outgoing call rollup": 2} {
		if got[label] != n {
			t.Errorf("impact %q = %d, want %d", label, got[label], n)
		}
	}
	if _, err := st.Sweep(ctx, policy, store.SweepOptions{Batch: 1, Pause: -1}); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{
		`SELECT COUNT(*) FROM app_outgoing_counts`:                                      "2", // the last 48 hours
		`SELECT COUNT(*) FROM app_outgoing_hourly_counts`:                               "2",
		`SELECT COUNT(*) FROM app_outgoing_daily_counts`:                                "4", // the last 30 days
		`SELECT COUNT(*) FROM app_outgoing_samples WHERE failed = 0`:                    "1",
		`SELECT COUNT(*) FROM app_outgoing_samples WHERE failed = 1`:                    "2",
		`SELECT COUNT(*) FROM app_outgoing_samples WHERE failed = 0 AND outcome = 'ok'`: "1",
	} {
		if got := rows(t, db, query); got[0] != want {
			t.Errorf("%s = %s, want %s", query, got[0], want)
		}
	}
}

func TestOutgoingQueriesUseIndexes(t *testing.T) {
	t.Parallel()
	_, db := openStoreWithDB(t)
	for _, q := range []string{
		`SELECT DISTINCT host FROM app_outgoing_daily_counts WHERE day = 1 AND project_id = 1`,
		`SELECT COUNT(*) FROM app_outgoing_samples WHERE project_id = 1 AND host = 'a' AND failed = 1 AND occurred_at >= 1 AND occurred_at < 2`,
		`SELECT id FROM app_outgoing_samples WHERE failed = 0 AND occurred_at < 1`,
		`SELECT period FROM app_outgoing_counts WHERE period < 1`,
		`SELECT hour FROM app_outgoing_hourly_counts WHERE hour < 1`,
	} {
		if plan := strings.Join(rows(t, db, `EXPLAIN QUERY PLAN `+q), "\n"); strings.Contains(plan, "SCAN") || !strings.Contains(plan, "SEARCH") {
			t.Errorf("%s reads the whole table:\n%s", q, plan)
		}
	}
}

// Upgrading fills the hourly totals from the 5-minute ones still kept, so
// the 24-hour range shows the last day straight away.
func TestUpgradeFillsHourlyOutgoingTotals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "faultbox.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, old, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 15); err != nil {
		t.Fatal(err)
	}
	ten := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC).UnixMilli()
	for _, q := range []string{
		`INSERT INTO projects (id, name, slug, api_key_hash, api_key_hint, api_key_rotated_at, status, created_at, updated_at)
		 VALUES (1, 'Shop', 'shop', x'01', 'hint', 0, 'active', 0, 0)`,
		fmt.Sprintf(`INSERT INTO app_outgoing_counts (period, project_id, environment, host, calls, ok, server_error, total_ms, max_ms, d3, d7) VALUES
		 (%[1]d, 1, 'production', 'pay.example.com', 3, 2, 1, 300, 200, 2, 1),
		 (%[1]d + 55 * 60000, 1, 'production', 'pay.example.com', 4, 4, 0, 100, 50, 4, 0),
		 (%[1]d + 65 * 60000, 1, 'production', 'pay.example.com', 1, 1, 0, 10, 10, 1, 0),
		 (%[1]d, 1, 'staging', 'pay.example.com', 2, 2, 0, 20, 10, 2, 0)`, ten),
	} {
		if _, err := old.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	got := rows(t, db, `SELECT hour, environment, calls, ok, server_error, total_ms, max_ms, d3, d7 FROM app_outgoing_hourly_counts ORDER BY hour, environment`)
	want := []string{
		fmt.Sprintf("%d|production|7|6|1|400|200|6|1", ten),
		fmt.Sprintf("%d|staging|2|2|0|20|10|2|0", ten),
		fmt.Sprintf("%d|production|1|1|0|10|10|1|0", ten+time.Hour.Milliseconds()),
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("hourly totals:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
