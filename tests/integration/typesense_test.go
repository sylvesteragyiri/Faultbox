package integration

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/notify"
	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/internal/tsmon"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func TestTypesenseTargets(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.OpenStore(t)
	if got, err := st.TypesenseStatuses(ctx); err != nil || len(got) != 0 {
		t.Fatalf("empty list = %+v, %v", got, err)
	}
	id, err := st.SaveTypesenseTarget(ctx, store.TypesenseTarget{Name: "Main", Endpoint: []byte("sealed"), Enabled: true, MemoryLimit: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveTypesenseTarget(ctx, store.TypesenseTarget{Name: "Main", Endpoint: []byte("other")}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate name error = %v", err)
	}
	// Saving without an endpoint keeps the sealed one.
	if _, err := st.SaveTypesenseTarget(ctx, store.TypesenseTarget{ID: id, Name: "Renamed", AlertEnabled: true, SlowSearchMs: 50}); err != nil {
		t.Fatal(err)
	}
	got, err := st.TypesenseStatus(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if g := got.Target; got.State != nil || g.Name != "Renamed" || string(g.Endpoint) != "sealed" || g.Enabled || !g.AlertEnabled || g.MemoryLimit != 0 || g.SlowSearchMs != 50 ||
		g.CreatedAt.IsZero() || !g.LastChecked.IsZero() || got.MemoryPercent() != -1 || got.DiskPercent() != -1 {
		t.Fatalf("after rename = %+v", got)
	}
	for name, err := range map[string]error{
		"save": func() error {
			_, err := st.SaveTypesenseTarget(ctx, store.TypesenseTarget{ID: id + 100, Name: "x"})
			return err
		}(),
		"read":   func() error { _, err := st.TypesenseStatus(ctx, id+100); return err }(),
		"delete": st.DeleteTypesenseTarget(ctx, id+100),
		"check": func() error {
			_, err := st.RecordTypesenseCheck(ctx, id+100, store.TypesenseState{At: time.Now()})
			return err
		}(),
		"fail": func() error { _, err := st.RecordTypesenseFailure(ctx, id+100, time.Now(), "No."); return err }(),
	} {
		if !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s of a missing server = %v", name, err)
		}
	}
}

func TestTypesenseHistory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.OpenStore(t)
	now := time.Date(2026, 6, 10, 12, 2, 0, 0, time.UTC)
	st.SetClock(func() time.Time { return now })
	id, err := st.SaveTypesenseTarget(ctx, store.TypesenseTarget{Name: "Main", Endpoint: []byte("sealed"), Enabled: true, SlowSearchMs: 5})
	if err != nil {
		t.Fatal(err)
	}
	check := func(at time.Time, problem string, memory, searchUs int64) store.TypesenseStreaks {
		t.Helper()
		streaks, err := st.RecordTypesenseCheck(ctx, id, store.TypesenseState{At: at, Version: "30.2", Role: store.TypesenseLeader, Problem: problem, MemoryUsed: memory, MemoryTotal: 200,
			ProcessMemory: memory / 2, SwapUsed: -1, DiskUsed: 10, DiskTotal: 100, CPUPercent: 7, SearchRate: 15, SearchUs: searchUs, WriteRate: 0, WriteUs: -1})
		if err != nil {
			t.Fatal(err)
		}
		return streaks
	}
	check(now.AddDate(0, 0, -3), "", 20, 100)
	if s := check(now.Add(-2*time.Minute), store.TypesenseNotReady, 150, 6000); s != (store.TypesenseStreaks{Unhealthy: 1, Slow: 1}) {
		t.Fatalf("streaks = %+v", s)
	}
	// No searches says nothing about their speed.
	if s := check(now.Add(-90*time.Second), store.TypesenseNotReady, 100, -1); s != (store.TypesenseStreaks{Unhealthy: 2, Slow: 1}) {
		t.Fatalf("streaks = %+v", s)
	}
	if s := check(now.Add(-time.Minute), "", 100, 5000); s != (store.TypesenseStreaks{}) {
		t.Fatalf("streaks = %+v", s)
	}
	want := store.TypesensePoint{At: now.Add(-2 * time.Minute), Checks: 3, Unhealthy: 2, MemoryPercent: 75, MemoryUsed: 150, MemoryTotal: 200, ProcessMemory: 75, SwapUsed: -1,
		DiskPercent: 10, DiskUsed: 10, DiskTotal: 100, CPUPercent: 7, SearchRate: 15, SearchUs: 6000, WriteUs: -1}
	samples, err := st.TypesenseSamples(ctx, id, 10)
	if err != nil || len(samples) != 2 || samples[0] != want {
		t.Fatalf("samples = %+v, %v\nwant %+v", samples, err, want)
	}

	// A failure keeps the figures, and adds no sample.
	for want := 1; want <= 2; want++ {
		if n, err := st.RecordTypesenseFailure(ctx, id, now, "No."); err != nil || n != want {
			t.Fatalf("failures = %d, %v", n, err)
		}
	}
	status, err := st.TypesenseStatus(ctx, id)
	if err != nil || status.State.MemoryUsed != 100 || status.MemoryPercent() != 50 || status.DiskPercent() != 10 || status.Target.LastError != "No." ||
		!status.Target.LastChecked.Equal(now) || !status.State.At.Equal(now.Add(-time.Minute)) {
		t.Fatalf("after failures = %+v, %v", status, err)
	}
	window := store.RedisWindow{Step: 30 * time.Minute, Steps: 48}
	points, err := st.TypesenseTrend(ctx, window, id)
	if err != nil || len(points) != 48 || points[47].Checks != 3 || points[47].SearchUs != 6000 || points[46].Checks != 0 || points[46].At.IsZero() {
		t.Fatalf("trend = %+v, %v", points, err)
	}
	trends, err := st.TypesenseTrends(ctx, window)
	if err != nil || len(trends) != 1 {
		t.Fatalf("trends = %+v, %v", trends, err)
	}
	for i, got := range trends[id] {
		if p := points[i]; got.At != p.At || got.Checks != p.Checks || got.MemoryPercent != p.MemoryPercent || got.DiskPercent != p.DiskPercent || got.SearchRate != p.SearchRate {
			t.Fatalf("step %d: %+v, want %+v", i, got, p)
		}
	}

	// The sweep removes what is older than issues are kept.
	if _, err := st.Sweep(ctx, store.Retention{ShortHours: 1, IssueDays: 1}, store.SweepOptions{Pause: -1}); err != nil {
		t.Fatal(err)
	}
	if samples, _ = st.TypesenseSamples(ctx, id, 10); len(samples) != 1 {
		t.Fatalf("after the sweep: %d samples", len(samples))
	}

	// Alerts end with the setting, everything else with the server.
	alert := store.ServerAlert{Rule: store.TypesenseDisk, Level: 80, Active: true, AlertedAt: now}
	if err := errors.Join(st.SaveTypesenseAlert(ctx, id, alert), st.SaveTypesenseAlert(ctx, id+100, alert)); err != nil {
		t.Fatal(err)
	}
	if alerts, err := st.TypesenseAlerts(ctx, id); err != nil || alerts[store.TypesenseDisk] != alert {
		t.Fatalf("alerts = %+v, %v", alerts, err)
	}
	if _, err := st.SaveTypesenseTarget(ctx, store.TypesenseTarget{ID: id, Name: "Main", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if alerts, err := st.TypesenseAlerts(ctx, id); err != nil || len(alerts) != 0 {
		t.Fatalf("alerts after turning them off = %+v, %v", alerts, err)
	}
	if err := st.DeleteTypesenseTarget(ctx, id); err != nil {
		t.Fatal(err)
	}
	if samples, _ = st.TypesenseSamples(ctx, id, 10); len(samples) != 0 {
		t.Fatalf("left after delete: %+v", samples)
	}
}

// Every right a key can have beyond monitoring is found, and finding it out
// changes nothing.
func TestTypesenseKeysWithMoreRightsAreRefused(t *testing.T) {
	t.Parallel()
	for right, want := range map[string]string{
		"*": "It can do everything, like the admin key.", "keys:list": "It can list the API keys.", "keys:create": "It can create API keys, even an admin key.",
		"collections:list": "It can list the collections.", "collections:create": "It can create collections.", "collections:update": "It can change collections.",
		"collections:delete": "It can delete collections.", "documents:search": "It can search documents.", "documents:get": "It can read documents.",
		"documents:export": "It can export documents.", "documents:create": "It can add documents.", "documents:import": "It can import documents.",
		"documents:update": "It can change documents.", "documents:delete": "It can delete documents.",
	} {
		t.Run(right, func(t *testing.T) {
			t.Parallel()
			ts := testutil.NewFakeTypesense(t)
			ts.Answer(func(a *testutil.TypesenseAnswers) {
				a.Keys[testutil.TypesenseKey] = append(a.Keys[testutil.TypesenseKey], right)
			})
			_, err := tsmon.Verify(t.Context(), tsmon.Login{URL: ts.URL, Key: testutil.TypesenseKey})
			var refused *tsmon.RightsError
			if !errors.As(err, &refused) || !slices.Equal(refused.Findings, []string{want}) {
				t.Fatalf("err = %v, %+v", err, refused)
			}
			if changed := ts.Changed(); len(changed) != 0 {
				t.Errorf("it changed something: %v", changed)
			}
		})
	}
	ts := testutil.NewFakeTypesense(t)
	if s, err := tsmon.Verify(t.Context(), tsmon.Login{URL: ts.URL, Key: testutil.TypesenseKey}); err != nil || s.Version != "30.2" {
		t.Fatalf("the monitoring key: %+v, %v", s, err)
	}
	// Each attempt is about a collection that can't exist.
	for _, r := range ts.Requests() {
		if strings.Contains(r, "/collections/") && !strings.Contains(r, "/collections/faultbox_check_") {
			t.Errorf("it tried %s", r)
		}
	}
	// When the answers don't come from Typesense's key check, the key isn't
	// taken for a harmless one.
	for name, change := range map[string]func(*testutil.TypesenseAnswers){
		"not ready": func(a *testutil.TypesenseAnswers) { a.Ready = false },
	} {
		ts.Answer(change)
		if _, err := tsmon.Verify(t.Context(), tsmon.Login{URL: ts.URL, Key: testutil.TypesenseAdminKey}); err == nil || !strings.Contains(err.Error(), "couldn't find out") {
			t.Errorf("%s: %v", name, err)
		}
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/debug", "/metrics.json", "/stats.json":
			_, _ = w.Write([]byte(`{}`))
		default:
			http.Error(w, "blocked", http.StatusForbidden)
		}
	}))
	defer proxy.Close()
	if _, err := tsmon.Verify(t.Context(), tsmon.Login{URL: proxy.URL, Key: "k"}); err == nil || !strings.Contains(err.Error(), "filtering proxy") {
		t.Errorf("behind a proxy: %v", err)
	}
}

func TestTypesenseCheckFailures(t *testing.T) {
	t.Parallel()
	const secret = "hunter2 at 10.0.0.9"
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); _, _ = w.Write([]byte(body)) }
	}
	after := func(path string, h http.HandlerFunc) http.HandlerFunc { // healthy up to path
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == path {
				h(w, r)
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"version":"30.2","state":1}`))
		}
	}
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		want    string
	}{
		"wrong key":        {after("/debug", answer(401, secret)), "rejected the API key"},
		"refused by proxy": {after("/debug", answer(403, secret)), "status 403"},
		"rate limits":      {after("/stats.json", answer(429, secret)), "rate limits"},
		"server error":     {after("/metrics.json", answer(502, secret)), "returned an error"},
		"not there":        {after("/metrics.json", answer(404, secret)), "not like Typesense"},
		"broken JSON":      {after("/stats.json", answer(200, `{"search_`+secret)), "not like Typesense"},
		"another server":   {answer(200, "<html>"+secret), "not like Typesense"},
		"other JSON":       {answer(200, `{"status":"`+secret+`"}`), "not like Typesense"},
		"proxy is up only": {answer(503, secret), "isn't ready"},
		"too large":        {after("/metrics.json", answer(200, `{"x":"`+strings.Repeat("a", 1<<20)+`"}`)), "too large"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			_, err := tsmon.Inspect(t.Context(), tsmon.Login{URL: srv.URL, Key: "hunter2"})
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "10.0.0.9") {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("redirect", func(t *testing.T) {
		t.Parallel()
		leaked := make(chan string, 10)
		other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { leaked <- r.Header.Get("X-TYPESENSE-API-KEY") }))
		defer other.Close()
		srv := httptest.NewServer(after("/debug", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) }))
		defer srv.Close()
		if _, err := tsmon.Inspect(t.Context(), tsmon.Login{URL: srv.URL, Key: "hunter2"}); err == nil || !strings.Contains(err.Error(), "redirects") {
			t.Errorf("err = %v", err)
		}
		if len(leaked) > 0 {
			t.Error("the redirect was followed")
		}
	})
	t.Run("no answer", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
		defer srv.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		if _, err := tsmon.Inspect(ctx, tsmon.Login{URL: srv.URL, Key: "k"}); err == nil || !strings.Contains(err.Error(), "in time") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("not running, wrong scheme, forbidden", func(t *testing.T) {
		t.Parallel()
		var lc net.ListenConfig
		ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_ = ln.Close()
		plain, secure := httptest.NewServer(http.NotFoundHandler()), httptest.NewTLSServer(http.NotFoundHandler())
		defer plain.Close()
		defer secure.Close()
		for url, want := range map[string]string{
			"http://" + ln.Addr().String():                 "refused the connection",
			"http://169.254.169.254":                       "metadata addresses are not allowed",
			"http://no-such-host.invalid:8108":             "could not be resolved",
			strings.Replace(plain.URL, "http", "https", 1): "doesn't use TLS",
			secure.URL: "certificate could not be verified",
		} {
			if _, err := tsmon.Inspect(t.Context(), tsmon.Login{URL: url, Key: "k"}); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v", url, err)
			}
		}
	})
}

type typesenseAlerts struct {
	mu   sync.Mutex
	sent []notify.Typesense
}

func (a *typesenseAlerts) TypesenseAlert(_ context.Context, _ int64, n notify.Typesense) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sent = append(a.sent, n)
	return nil
}

func (a *typesenseAlerts) take() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, n := range a.sent {
		if n.Recovered {
			n.Rule += " recovered"
		}
		out = append(out, n.Rule)
	}
	a.sent = nil
	return strings.Join(out, ", ")
}

// typesenseLab is a collector with a clock, watching one fake server.
type typesenseLab struct {
	t      *testing.T
	st     *store.Store
	ts     *testutil.FakeTypesense
	key    []byte
	target store.TypesenseTarget
	c      *tsmon.Collector
	alerts *typesenseAlerts
	now    time.Time
}

func newTypesenseLab(t *testing.T) *typesenseLab {
	t.Helper()
	l := &typesenseLab{t: t, st: testutil.OpenStore(t), ts: testutil.NewFakeTypesense(t), key: make([]byte, 32), alerts: &typesenseAlerts{},
		now: time.Now().UTC().Truncate(time.Hour)}
	sealed, err := tsmon.Login{URL: l.ts.URL, Key: testutil.TypesenseKey}.Seal(l.key)
	if err != nil {
		t.Fatal(err)
	}
	l.target = store.TypesenseTarget{Name: "Main", Endpoint: sealed, Enabled: true, AlertEnabled: true, SlowSearchMs: 50}
	if l.target.ID, err = l.st.SaveTypesenseTarget(t.Context(), l.target); err != nil {
		t.Fatal(err)
	}
	l.restart()
	return l
}

func (l *typesenseLab) restart() {
	l.c = tsmon.New(l.st, l.key, l.alerts, testutil.Logger(l.t))
	l.c.SetClock(func() time.Time { return l.now })
}

// check moves the clock by a minute, a number of times, and returns what the
// last check stored.
func (l *typesenseLab) check(times int) store.TypesenseStatus {
	l.t.Helper()
	for range times {
		l.now = l.now.Add(time.Minute)
		if err := l.c.Poll(l.t.Context()); err != nil {
			l.t.Fatal(err)
		}
	}
	status, err := l.st.TypesenseStatus(l.t.Context(), l.target.ID)
	if err != nil {
		l.t.Fatal(err)
	}
	return status
}

func TestTypesenseCollector(t *testing.T) {
	t.Parallel()
	l := newTypesenseLab(t)
	s := l.check(1)
	want := store.TypesenseState{At: l.now, Version: "30.2", Role: store.TypesenseLeader, MemoryUsed: 8 << 30, MemoryTotal: 16 << 30, ProcessMemory: 6 << 30, SwapUsed: 0,
		DiskUsed: 40 << 30, DiskTotal: 100 << 30, CPUPercent: 12, SearchRate: 246, SearchUs: 3250, WriteRate: 20, WriteUs: 4000}
	if s.Target.LastError != "" || s.State == nil || *s.State != want {
		t.Fatalf("status = %+v\nstate %+v", s.Target, s.State)
	}
	// Rights are only tried out when a key is entered.
	if got := l.ts.Requests(); !slices.Equal(got, []string{"GET /health", "GET /debug", "GET /metrics.json", "GET /stats.json"}) {
		t.Fatalf("a check asked %v", got)
	}
	for name, tc := range map[string]struct {
		change        func(*testutil.TypesenseAnswers)
		problem, role string
	}{
		"follower":      {func(a *testutil.TypesenseAnswers) { a.State = 4 }, "", store.TypesenseFollower},
		"candidate":     {func(a *testutil.TypesenseAnswers) { a.State = 3 }, store.TypesenseNoLeader, ""},
		"starting":      {func(a *testutil.TypesenseAnswers) { a.Ready, a.State = false, 0 }, store.TypesenseNotReady, ""},
		"out of memory": {func(a *testutil.TypesenseAnswers) { a.ResourceError = "OUT_OF_MEMORY" }, store.TypesenseOutOfMemory, store.TypesenseLeader},
		"out of disk":   {func(a *testutil.TypesenseAnswers) { a.ResourceError = "OUT_OF_DISK" }, store.TypesenseOutOfDisk, store.TypesenseLeader},
		"new problem":   {func(a *testutil.TypesenseAnswers) { a.ResourceError = "OUT_OF_LUCK" }, store.TypesenseNotReady, store.TypesenseLeader},
	} {
		l.ts.Answer(func(a *testutil.TypesenseAnswers) { *a = testutil.HealthyTypesense(); tc.change(a) })
		if s := l.check(1); s.Target.LastError != "" || s.State.Problem != tc.problem || s.State.Role != tc.role {
			t.Errorf("%s: %q, %+v", name, s.Target.LastError, s.State)
		}
	}

	// A paused server isn't contacted.
	l.target.Enabled = false
	if _, err := l.st.SaveTypesenseTarget(t.Context(), l.target); err != nil {
		t.Fatal(err)
	}
	l.ts.Requests()
	if l.check(1); len(l.ts.Requests()) != 0 {
		t.Error("a paused server was checked")
	}
	// Nor one whose login can't be read.
	l.target.Enabled, l.key = true, []byte("another key of 32 bytes, exactly")
	if _, err := l.st.SaveTypesenseTarget(t.Context(), l.target); err != nil {
		t.Fatal(err)
	}
	l.restart()
	if s := l.check(1); !strings.Contains(s.Target.LastError, "FAULTBOX_SECRET") || len(l.ts.Requests()) != 0 {
		t.Fatalf("reason = %q", s.Target.LastError)
	}
}

func TestTypesenseAlerts(t *testing.T) {
	t.Parallel()
	l := newTypesenseLab(t)
	expect := func(step, want string) {
		t.Helper()
		if got := l.alerts.take(); got != want {
			t.Fatalf("%s: sent %q, want %q", step, got, want)
		}
	}
	answer := func(change func(*testutil.TypesenseAnswers)) {
		l.ts.Answer(func(a *testutil.TypesenseAnswers) { *a = testutil.HealthyTypesense(); change(a) })
	}
	healthy := func(*testutil.TypesenseAnswers) {}
	l.check(1)
	expect("healthy", "")

	// A deleted key is as good as no answer: told once, also after a restart.
	answer(func(a *testutil.TypesenseAnswers) { delete(a.Keys, testutil.TypesenseKey) })
	l.check(2)
	expect("two failures", "")
	l.check(1)
	expect("three failures", "unreachable")
	l.restart()
	l.check(1)
	expect("after a restart", "")
	answer(healthy)
	l.check(1)
	expect("back", "unreachable recovered")

	// A normal restart stays quiet, a long one doesn't.
	answer(func(a *testutil.TypesenseAnswers) { a.Ready = false })
	l.check(4)
	answer(healthy)
	l.check(1)
	expect("a restart of Typesense", "")
	answer(func(a *testutil.TypesenseAnswers) { a.Ready = false })
	l.check(5)
	expect("not ready", "unhealthy")
	answer(func(a *testutil.TypesenseAnswers) { a.ResourceError = "OUT_OF_DISK" })
	l.check(1)
	expect("out of disk is worse", "unhealthy")
	answer(healthy)
	l.check(1)
	expect("healthy again", "unhealthy recovered")

	// Each threshold once, and only the highest passed.
	memory := func(used string) {
		answer(func(a *testutil.TypesenseAnswers) {
			a.Metrics["system_memory_total_bytes"], a.Metrics["system_memory_used_bytes"] = "100", used
		})
	}
	memory("91")
	l.check(2)
	if sent := l.alerts.sent; len(sent) != 1 || sent[0].Threshold != 90 || sent[0].Percent != 91 || sent[0].UsedBytes != 91 {
		t.Fatalf("memory: %+v", sent)
	}
	expect("91%", "memory")
	memory("85")
	l.check(1)
	memory("92")
	l.check(1)
	expect("up and down", "")
	memory("96")
	l.check(1)
	expect("96%", "memory")
	memory("10")
	l.check(16)
	memory("81")
	l.check(1)
	expect("after a quiet quarter", "memory")
	answer(func(a *testutil.TypesenseAnswers) { a.Metrics["system_disk_used_bytes"] = "101361628774" })
	l.check(1)
	expect("disk", "disk")

	// Slow for five checks that saw searches; the others don't count.
	slow := func(a *testutil.TypesenseAnswers) { a.Stats["search_latency_ms"] = 80 }
	answer(slow)
	l.check(3)
	answer(func(a *testutil.TypesenseAnswers) { slow(a); a.Stats["search_requests_per_second"] = 0 })
	l.check(6)
	expect("no searches", "")
	answer(slow)
	l.check(1)
	expect("four slow checks", "")
	l.check(1)
	expect("five slow checks", "slow")

	// Turned off, nothing is sent.
	l.target.AlertEnabled = false
	if _, err := l.st.SaveTypesenseTarget(t.Context(), l.target); err != nil {
		t.Fatal(err)
	}
	memory("99")
	l.check(1)
	expect("alerts off", "")
}

func TestTypesenseCollectorStopsAtOnce(t *testing.T) {
	t.Parallel()
	l := newTypesenseLab(t)
	asked := make(chan struct{}, 10)
	l.ts.Answer(func(a *testutil.TypesenseAnswers) {
		a.Override = func(_ http.ResponseWriter, r *http.Request) { asked <- struct{}{}; <-r.Context().Done() }
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); l.c.Run(ctx) }()
	<-asked
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the collector didn't stop")
	}
	if s, err := l.st.TypesenseStatus(t.Context(), l.target.ID); err != nil || !s.Target.LastChecked.IsZero() {
		t.Fatalf("stopping counted as a failed check: %+v, %v", s, err)
	}
}
