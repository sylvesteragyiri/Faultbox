package integration

import (
	"context"
	"errors"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/notify"
	"github.com/sylvesteragyiri/faultbox/internal/pgmon"
	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func TestPostgresTargets(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.OpenStore(t)
	if got, err := st.PostgresStatuses(ctx); err != nil || len(got) != 0 {
		t.Fatalf("empty list = %+v, %v", got, err)
	}
	id, err := st.SavePostgresTarget(ctx, store.PostgresTarget{Name: "Main", Endpoint: []byte("sealed"), Enabled: true, StuckMinutes: 5, IgnoreApps: "pg_dump"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SavePostgresTarget(ctx, store.PostgresTarget{Name: "Main", Endpoint: []byte("other")}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate name error = %v", err)
	}
	// Saving without an endpoint keeps the sealed one.
	if _, err := st.SavePostgresTarget(ctx, store.PostgresTarget{ID: id, Name: "Renamed", AlertEnabled: true, BlockedMinutes: 2}); err != nil {
		t.Fatal(err)
	}
	got, err := st.PostgresStatus(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if g := got.Target; got.State != nil || g.Name != "Renamed" || string(g.Endpoint) != "sealed" || g.Enabled || !g.AlertEnabled || g.StuckMinutes != 0 ||
		g.BlockedMinutes != 2 || g.IgnoreApps != "" || g.CreatedAt.IsZero() || !g.LastChecked.IsZero() {
		t.Fatalf("after rename = %+v", got)
	}
	if _, err := st.SavePostgresTarget(ctx, store.PostgresTarget{ID: id, Name: "Renamed", Endpoint: []byte("new")}); err != nil {
		t.Fatal(err)
	}
	if got, err := st.PostgresStatus(ctx, id); err != nil || string(got.Target.Endpoint) != "new" {
		t.Fatalf("after a new endpoint = %+v, %v", got, err)
	}
	if _, err := st.SavePostgresTarget(ctx, store.PostgresTarget{ID: id + 100, Name: "Missing"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing server error = %v", err)
	}
	if _, err := st.PostgresStatus(ctx, id+100); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing server = %v", err)
	}
	if err := st.DeletePostgresTarget(ctx, id+100); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("delete missing server = %v", err)
	}
}

func TestPostgresHistory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.OpenStore(t)
	now := time.Date(2026, 6, 10, 12, 2, 0, 0, time.UTC)
	st.SetClock(func() time.Time { return now })
	id, err := st.SavePostgresTarget(ctx, store.PostgresTarget{Name: "Main", Endpoint: []byte("sealed"), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	check := func(at time.Time, connections, blocked int64, counts store.PostgresCounts, sizes ...store.PostgresSize) {
		t.Helper()
		state := store.PostgresState{At: at, Version: "17.12", StartedAt: now.Add(-time.Hour), MaxConnections: 50, Connections: connections, Blocked: blocked,
			Sessions: []store.PostgresSession{{PID: connections, Waiting: true, BlockedBy: []int64{7}}}, Clients: []store.PostgresClient{{User: "app", Connections: connections}}}
		for _, s := range sizes {
			state.SizeBytes += s.Bytes
		}
		if err := st.RecordPostgresCheck(ctx, store.PostgresCheck{TargetID: id, State: state, Counts: counts, Sizes: sizes}); err != nil {
			t.Fatal(err)
		}
	}
	size := func(name string, bytes int64) store.PostgresSize {
		return store.PostgresSize{Database: name, Bytes: bytes}
	}
	check(now.AddDate(0, 0, -3), 5, 0, store.PostgresCounts{}, size("shop", 100), size("dropped", 9))
	check(now.Add(-2*time.Minute), 30, 0, store.PostgresCounts{CoveredMs: 60_000, Commits: 100, Rollbacks: 2, BlocksHit: 90, BlocksRead: 10, Deadlocks: 1}, size("shop", 300), size("new", 50))
	check(now.Add(-time.Minute), 10, 2, store.PostgresCounts{CoveredMs: 60_000, Commits: 20, BlocksHit: 9, BlocksRead: 1, TempBytes: 5})
	// The step keeps the highest levels and adds up the counts.
	samples, err := st.PostgresSamples(ctx, id, 10)
	if err != nil || len(samples) != 2 {
		t.Fatalf("samples = %+v, %v", samples, err)
	}
	want := store.PostgresPoint{At: now.Add(-2 * time.Minute), Checks: 2, Connections: 30, MaxConnections: 50, Percent: 60, Blocked: 2, SizeBytes: 350,
		PostgresCounts: store.PostgresCounts{CoveredMs: 120_000, Commits: 120, Rollbacks: 2, BlocksHit: 99, BlocksRead: 11, TempBytes: 5, Deadlocks: 1}}
	if samples[0] != want || samples[0].PerMinute() != 61 || samples[0].HitPercent() != 900 {
		t.Fatalf("sample = %+v, %d per minute, %d hits", samples[0], samples[0].PerMinute(), samples[0].HitPercent())
	}
	status, err := st.PostgresStatus(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if s := status.State; s.Connections != 10 || s.SizeBytes != 350 || s.Percent() != 20 || !reflect.DeepEqual(s.Sessions, []store.PostgresSession{{PID: 10, Waiting: true, BlockedBy: []int64{7}}}) || len(s.Clients) != 1 {
		t.Fatalf("state = %+v", s)
	}
	sizes, err := st.PostgresSizes(ctx, id, 30)
	if err != nil || len(sizes) != 2 || sizes[0].Database != "shop" || sizes[0].Change() != 200 || !sizes[0].Since.Equal(time.Date(2026, 6, 7, 0, 0, 0, 0, time.UTC)) ||
		sizes[1].Database != "new" || !sizes[1].Since.IsZero() {
		t.Fatalf("sizes = %+v, %v", sizes, err)
	}

	// A failure keeps the figures, and adds no sample.
	for want := 1; want <= 2; want++ {
		if n, err := st.RecordPostgresFailure(ctx, id, now, "No."); err != nil || n != want {
			t.Fatalf("failures = %d, %v", n, err)
		}
	}
	status, _ = st.PostgresStatus(ctx, id)
	if status.State.Connections != 10 || status.Target.LastError != "No." || !status.Target.LastChecked.Equal(now) || !status.State.At.Equal(now.Add(-time.Minute)) {
		t.Fatalf("after failures = %+v", status)
	}
	window := store.RedisWindow{Step: 30 * time.Minute, Steps: 48}
	points, err := st.PostgresTrend(ctx, window, id)
	if err != nil || len(points) != 48 || points[47].Checks != 2 || points[47].PostgresCounts != want.PostgresCounts || points[46].Checks != 0 || points[46].At.IsZero() {
		t.Fatalf("trend = %+v, %v", points, err)
	}
	if points, err := st.PostgresTrend(ctx, window, id+100); err != nil || points != nil {
		t.Fatalf("trend of a missing server = %+v, %v", points, err)
	}
	// The list's trends agree with it in what they have.
	trends, err := st.PostgresTrends(ctx, window)
	if err != nil || len(trends) != 1 || len(trends[id]) != 48 {
		t.Fatalf("trends = %+v, %v", trends, err)
	}
	for i, got := range trends[id] {
		p := points[i]
		if got.At != p.At || got.Checks != p.Checks || got.Connections != p.Connections || got.Percent != p.Percent || got.MaxConnections != p.MaxConnections || got.PerMinute() != p.PerMinute() {
			t.Fatalf("step %d: %+v, want %+v", i, got, p)
		}
	}

	// A full server counts as all connections in use, and as reached.
	if limit, err := st.RecordPostgresFull(ctx, id, now, "Full."); err != nil || limit != 50 {
		t.Fatalf("full = %d, %v", limit, err)
	}
	status, _ = st.PostgresStatus(ctx, id)
	samples, _ = st.PostgresSamples(ctx, id, 1)
	if status.State.Percent() != 100 || status.Target.Failures != 0 || samples[0].Percent != 100 || samples[0].SizeBytes != 350 {
		t.Fatalf("after full = %+v, %+v", status, samples)
	}
	for _, err := range []error{
		st.RecordPostgresCheck(ctx, store.PostgresCheck{TargetID: id + 100, State: store.PostgresState{At: now}}),
		func() error { _, err := st.RecordPostgresFailure(ctx, id+100, now, "No."); return err }(),
		func() error { _, err := st.RecordPostgresFull(ctx, id+100, now, "Full."); return err }(),
	} {
		if !errors.Is(err, store.ErrNotFound) {
			t.Errorf("recording for a missing server = %v", err)
		}
	}

	// The sweep removes what is older than issues are kept.
	if _, err := st.Sweep(ctx, store.Retention{ShortHours: 1, IssueDays: 1}, store.SweepOptions{Pause: -1}); err != nil {
		t.Fatal(err)
	}
	samples, _ = st.PostgresSamples(ctx, id, 10)
	sizes, _ = st.PostgresSizes(ctx, id, 30)
	if len(samples) != 1 || len(sizes) != 2 || !sizes[0].Since.IsZero() {
		t.Fatalf("after the sweep: %d samples, sizes %+v", len(samples), sizes)
	}

	// Alerts end with the setting, everything else with the server.
	alert := store.PostgresAlert{Rule: store.PostgresStuck, Level: 1, Active: true, AlertedAt: now}
	if err := errors.Join(st.SavePostgresAlert(ctx, id, alert), st.SavePostgresAlert(ctx, id+100, alert)); err != nil {
		t.Fatal(err)
	}
	if alerts, err := st.PostgresAlerts(ctx, id); err != nil || alerts[store.PostgresStuck] != alert {
		t.Fatalf("alerts = %+v, %v", alerts, err)
	}
	if _, err := st.SavePostgresTarget(ctx, store.PostgresTarget{ID: id, Name: "Main", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if alerts, err := st.PostgresAlerts(ctx, id); err != nil || len(alerts) != 0 {
		t.Fatalf("alerts after turning them off = %+v, %v", alerts, err)
	}
	if err := st.DeletePostgresTarget(ctx, id); err != nil {
		t.Fatal(err)
	}
	samples, _ = st.PostgresSamples(ctx, id, 10)
	sizes, _ = st.PostgresSizes(ctx, id, 30)
	if len(samples)+len(sizes) != 0 {
		t.Fatalf("left after delete: %+v, %+v", samples, sizes)
	}
}

type postgresAlerts struct {
	mu   sync.Mutex
	sent []notify.Postgres
}

func (a *postgresAlerts) PostgresAlert(_ context.Context, _ int64, p notify.Postgres) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sent = append(a.sent, p)
	return nil
}

func (a *postgresAlerts) take() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, p := range a.sent {
		if p.Recovered {
			p.Rule += " recovered"
		}
		out = append(out, p.Rule)
	}
	a.sent = nil
	return strings.Join(out, ", ")
}

// postgresLab is a collector with a clock, watching one fake server.
type postgresLab struct {
	t      *testing.T
	st     *store.Store
	db     *testutil.FakePostgres
	key    []byte
	target store.PostgresTarget
	c      *pgmon.Collector
	alerts *postgresAlerts
	now    time.Time
}

func newPostgresLab(t *testing.T) *postgresLab {
	t.Helper()
	l := &postgresLab{t: t, st: testutil.OpenStore(t), db: testutil.NewFakePostgres(t), key: make([]byte, 32), alerts: &postgresAlerts{},
		now: time.Now().UTC().Truncate(time.Hour)}
	sealed, err := auth.Seal(l.key, []byte(l.db.URL))
	if err != nil {
		t.Fatal(err)
	}
	l.target = store.PostgresTarget{Name: "Main", Endpoint: sealed, Enabled: true, AlertEnabled: true, StuckMinutes: 5, BlockedMinutes: 1, IgnoreApps: "pg_dump"}
	if l.target.ID, err = l.st.SavePostgresTarget(t.Context(), l.target); err != nil {
		t.Fatal(err)
	}
	l.restart()
	return l
}

func (l *postgresLab) restart() {
	l.c = pgmon.New(l.st, l.key, l.alerts, testutil.Logger(l.t))
	l.c.SetClock(func() time.Time { return l.now })
}

// check moves the clock and returns what a check stored.
func (l *postgresLab) check(after time.Duration) store.PostgresStatus {
	l.t.Helper()
	l.now = l.now.Add(after)
	if err := l.c.Poll(l.t.Context()); err != nil {
		l.t.Fatal(err)
	}
	status, err := l.st.PostgresStatus(l.t.Context(), l.target.ID)
	if err != nil {
		l.t.Fatal(err)
	}
	return status
}

func TestPostgresCollector(t *testing.T) {
	t.Parallel()
	l := newPostgresLab(t)
	l.db.Answer(func(a *testutil.PostgresAnswers) {
		a.Rows["sessions"] = [][]any{{7, "shop", "app", "horizon", "active", true, 9000, 9100, 8000, "8,0", "UPDATE users SET email = 'jane@example.com' WHERE id = $$secret$$"}}
	})
	s := l.check(0)
	if s.Target.LastError != "" || s.State == nil {
		t.Fatalf("status = %+v", s)
	}
	if st := s.State; st.Version != "17.12" || st.Connections != 12 || st.MaxConnections != 100 || st.Active != 2 || st.Idle != 9 || st.IdleInTransaction != 1 ||
		st.LongestQueryMs != 1500 || st.LongestTxMs != 2500 || st.LongestBlockedMs != 8000 || st.SizeBytes != 5<<30+8<<20 || len(st.Clients) != 2 || len(st.Sessions) != 1 {
		t.Fatalf("state = %+v", st)
	}
	if p := s.State.Sessions[0]; p.Query != "UPDATE users SET email = ? WHERE id = ?" || !slices.Equal(p.BlockedBy, []int64{8}) || !p.Waiting {
		t.Fatalf("session = %+v", p)
	}
	hourly := []string{"roles", "tables", "server", "activity", "clients", "sessions", "counters", "sizes"}
	if got := l.db.Queries(); !slices.Equal(got, hourly) {
		t.Fatalf("first check asked %v", got)
	}

	// Rates come from the difference to the last check, sizes once an hour.
	l.db.Answer(func(a *testutil.PostgresAnswers) {
		a.Rows["counters"] = [][]any{{"shop", 1600, 10, 9000, 1000, 0, 0, 0}, {"postgres", 50, 0, 100, 0, 0, 0, 0}}
	})
	l.check(time.Minute)
	if got := l.db.Queries(); slices.Contains(got, "sizes") || slices.Contains(got, "tables") || !slices.Contains(got, "roles") {
		t.Fatalf("second check asked %v", got)
	}
	samples, err := l.st.PostgresSamples(t.Context(), l.target.ID, 5)
	if err != nil || len(samples) != 1 || samples[0].Commits != 600 || samples[0].PerMinute() != 600 || samples[0].Checks != 2 {
		t.Fatalf("samples = %+v, %v", samples, err)
	}
	l.check(time.Hour)
	if got := l.db.Queries(); !slices.Equal(got, hourly) {
		t.Fatalf("an hour later it asked %v", got)
	}

	// Without the sizes, for example on a slow disk, the rest still counts.
	l.db.Answer(func(a *testutil.PostgresAnswers) { a.QueryErrors["sizes"] = [2]string{"57014", "canceling statement"} })
	if s := l.check(time.Hour); s.Target.LastError != "" || s.State.SizeBytes != 5<<30+8<<20 || !s.State.At.Equal(l.now) {
		t.Fatalf("without sizes = %+v", s)
	}

	// A paused server isn't contacted.
	l.target.Enabled = false
	if _, err := l.st.SavePostgresTarget(t.Context(), l.target); err != nil {
		t.Fatal(err)
	}
	logins := l.db.Logins()
	if l.check(time.Minute); l.db.Logins() != logins {
		t.Error("a paused server was checked")
	}
}

func TestPostgresUserThatGainedRightsIsNotUsed(t *testing.T) {
	t.Parallel()
	l := newPostgresLab(t)
	l.check(0)
	l.db.Queries()
	l.db.Answer(func(a *testutil.PostgresAnswers) { a.Rows["roles"] = [][]any{{"member", "app_owner"}} })
	s := l.check(time.Minute)
	if !strings.Contains(s.Target.LastError, "can do more than monitor") || strings.Contains(s.Target.LastError, "app_owner") {
		t.Fatalf("reason = %q", s.Target.LastError)
	}
	if got := l.db.Queries(); !slices.Equal(got, []string{"roles"}) {
		t.Fatalf("it still read %v", got)
	}
}

func TestPostgresCheckFailures(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*testutil.PostgresAnswers)
		want   string
	}{
		"password": {func(a *testutil.PostgresAnswers) {
			a.LoginError = [2]string{"28P01", `password authentication failed for user "hunter"`}
		}, "rejected the user or password"},
		"address": {func(a *testutil.PostgresAnswers) {
			a.LoginError = [2]string{"28000", `no pg_hba.conf entry for host "hunter"`}
		}, "pg_hba.conf"},
		"database": {func(a *testutil.PostgresAnswers) {
			a.LoginError = [2]string{"3D000", `database "hunter" does not exist`}
		}, "doesn't exist"},
		"own limit": {func(a *testutil.PostgresAnswers) {
			a.LoginError = [2]string{"53300", `too many connections for role "hunter"`}
		}, "own connection limit"},
		"starting": {func(a *testutil.PostgresAnswers) {
			a.LoginError = [2]string{"57P03", "the database system is starting up"}
		}, "starting up"},
		"pooler": {func(a *testutil.PostgresAnswers) {
			a.LoginError = [2]string{"08P01", "unsupported startup parameter: hunter"}
		}, "pooler"},
		"slow query":    {func(a *testutil.PostgresAnswers) { a.QueryErrors["activity"] = [2]string{"57014", "hunter"} }, "in time"},
		"other error":   {func(a *testutil.PostgresAnswers) { a.QueryErrors["counters"] = [2]string{"XX000", "hunter"} }, "returned an error"},
		"no statistics": {func(a *testutil.PostgresAnswers) { a.Rows["server"][0][4] = false }, "pg_read_all_stats"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := testutil.NewFakePostgres(t)
			db.Answer(tc.change)
			_, err := pgmon.Inspect(t.Context(), db.URL, pgmon.Want{Sizes: true, Tables: true})
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "hunter") {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("no answer", func(t *testing.T) {
		t.Parallel()
		db := testutil.NewFakePostgres(t)
		db.Answer(func(a *testutil.PostgresAnswers) { a.Silent = true })
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		if _, err := pgmon.Inspect(ctx, db.URL, pgmon.Want{}); err == nil || !strings.Contains(err.Error(), "in time") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("not running, no TLS, forbidden", func(t *testing.T) {
		t.Parallel()
		var lc net.ListenConfig
		ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_ = ln.Close()
		for url, want := range map[string]string{
			"postgres://u:p@" + ln.Addr().String() + "/x": "refused the connection",
			"postgres://u:p@169.254.169.254/x":            "metadata addresses are not allowed",
			"postgres://u:p@no-such-host.invalid/x":       "could not be resolved",
			"postgres://u:p@localhost/x?sslmode=allow":    "must be verify-full, require or disable",
		} {
			if _, err := pgmon.Inspect(t.Context(), url, pgmon.Want{}); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v", url, err)
			}
		}
	})
}

func TestPostgresAlerts(t *testing.T) {
	t.Parallel()
	l := newPostgresLab(t)
	expect := func(step, want string) {
		t.Helper()
		if got := l.alerts.take(); got != want {
			t.Fatalf("%s: sent %q, want %q", step, got, want)
		}
	}
	login := func(code, message string) {
		l.db.Answer(func(a *testutil.PostgresAnswers) { a.LoginError = [2]string{code, message} })
	}
	l.check(0)
	expect("healthy", "")

	// Three failures in a row, once, also after a restart.
	login("57P03", "starting")
	l.check(time.Minute)
	l.check(time.Minute)
	expect("two failures", "")
	l.check(time.Minute)
	expect("three failures", "unreachable")
	l.restart()
	l.check(time.Minute)
	expect("after a restart", "")
	login("", "")
	l.check(time.Minute)
	expect("back", "unreachable recovered")

	// A full server isn't unreachable.
	login("53300", "sorry, too many clients already")
	for range 4 {
		l.check(time.Minute)
	}
	expect("full", "connections")
	login("", "")
	l.check(time.Minute)
	expect("room again", "")
	connections := func(n int) {
		l.db.Answer(func(a *testutil.PostgresAnswers) { a.Rows["activity"] = [][]any{{n, 2, 9, 1, 1500, 2500, 0}} })
	}
	connections(85)
	l.check(5 * time.Minute)
	expect("85% soon after", "")
	connections(10)
	l.check(time.Minute)
	l.check(15 * time.Minute)
	connections(85)
	l.check(time.Minute)
	expect("85% after a quiet quarter", "connections")

	// A backup may run long, anything else not.
	sessions := func(app string) {
		l.db.Answer(func(a *testutil.PostgresAnswers) {
			a.Rows["sessions"] = [][]any{{7, "shop", "app", app, "active", false, 900_000, 900_000, 0, "", "COPY users TO stdout"}}
		})
	}
	sessions("pg_dump")
	l.check(time.Minute)
	expect("backup", "")
	sessions("report")
	l.check(time.Minute)
	expect("report", "stuck")

	// Turned off, nothing is sent.
	l.target.AlertEnabled = false
	if _, err := l.st.SavePostgresTarget(t.Context(), l.target); err != nil {
		t.Fatal(err)
	}
	connections(100)
	l.check(time.Minute)
	expect("alerts off", "")
}

func TestPostgresURLSealedWithAnotherSecret(t *testing.T) {
	t.Parallel()
	l := newPostgresLab(t)
	l.key = []byte("another key of 32 bytes, exactly")
	l.restart()
	if s := l.check(0); !strings.Contains(s.Target.LastError, "FAULTBOX_SECRET") || l.db.Logins() != 0 {
		t.Fatalf("reason = %q", s.Target.LastError)
	}
}

// Twenty servers that don't answer are the worst case: a round has to end
// before the next one is due, and stopping must not wait for them.
func TestPostgresCollectorStopsAtOnce(t *testing.T) {
	t.Parallel()
	l := newPostgresLab(t)
	l.db.Answer(func(a *testutil.PostgresAnswers) { a.Silent = true })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); l.c.Run(ctx) }()
	for l.db.Logins() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the collector didn't stop")
	}
	if s, err := l.st.PostgresStatus(t.Context(), l.target.ID); err != nil || !s.Target.LastChecked.IsZero() {
		t.Fatalf("stopping counted as a failed check: %+v, %v", s, err)
	}
}
