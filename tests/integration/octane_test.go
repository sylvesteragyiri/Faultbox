package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/notify"
	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// octaneRig sends Octane reports against a clock the test moves by minutes.
type octaneRig struct {
	*notifyRig
	clock atomic.Int64 // ms
	url   string
}

func newOctaneRig(t *testing.T) *octaneRig {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(srv.Close)
	st := testutil.OpenStore(t)
	r := &octaneRig{notifyRig: &notifyRig{t: t, st: st, mailer: &recordingMailer{}}, url: srv.URL}
	r.clock.Store(time.Date(2026, 12, 1, 12, 5, 0, 0, time.UTC).UnixMilli())
	st.SetClock(r.now)
	r.shop, _ = testutil.NewProjectKey(t, st, "Shop")
	r.n = notify.New(notify.Options{
		Store: st, Logger: testutil.Logger(t), Key: testKey, PublicURL: "https://errors.example.com/", Version: "test", Mailer: r.mailer, Now: r.now,
	})
	if err := r.n.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.n.Shutdown(context.Background()) })
	return r
}

func (r *octaneRig) now() time.Time { return time.UnixMilli(r.clock.Load()).UTC() }

func (r *octaneRig) minutes(n int) { r.clock.Add(int64(n) * time.Minute.Milliseconds()) }

func (r *octaneRig) report(o store.NewOctaneReport) {
	r.t.Helper()
	if o.Environment == "" {
		o.Environment = "production"
	}
	if _, _, err := r.st.IngestTelemetry(context.Background(), r.shop.ID, store.TelemetryBatch{BatchID: testutil.NewEventID(), Octane: &o}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *octaneRig) worker(id, state string) store.NewOctaneWorker {
	return store.NewOctaneWorker{UUID: id, Host: "web-1", State: state, StartedAt: r.now().Add(-time.Minute), ActiveAt: r.now(), Requests: 10, Memory: 30 << 20}
}

func (r *octaneRig) stuck(id, worker, end string, d time.Duration) store.NewOctaneRequest {
	return store.NewOctaneRequest{
		UUID: id, WorkerUUID: worker, Host: "web-1", Method: "GET", Route: "/orders/{order}", UserID: "42", Stuck: true, End: end,
		StartedAt: r.now().Add(-d), DurationMs: d.Milliseconds(),
	}
}

func (r *octaneRig) totals() store.OctaneTotals {
	r.t.Helper()
	t, _, err := r.st.OctaneOverview(context.Background(), store.TelemetryScope{}, store.OutgoingWindow{Recent: 24 * time.Hour})
	if err != nil {
		r.t.Fatal(err)
	}
	return t
}

// check runs the alerts twice, as two ticks would, and returns new subjects.
func (r *octaneRig) check() []string {
	r.t.Helper()
	before := len(r.history(store.NotificationFilter{Limit: 100}))
	for range 2 {
		if err := r.n.CheckOctane(context.Background()); err != nil {
			r.t.Fatal(err)
		}
	}
	r.flush()
	rows := r.history(store.NotificationFilter{Limit: 100})
	var out []string
	for _, n := range rows[:len(rows)-before] {
		out = append(out, n.Subject)
	}
	return out
}

func (r *octaneRig) expect(step string, want ...string) {
	r.t.Helper()
	got := r.check()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		r.t.Fatalf("%s: alerts %q, want %q", step, got, want)
	}
}

func (r *octaneRig) channel(edit func(*store.Channel)) {
	r.webhook("Ops", r.url, "secret", func(c *store.Channel) {
		c.OnNewIssue, c.OnRegression, c.OnQueueFailure, c.Cooldown = false, false, false, 10
		edit(c)
	})
}

func TestOctaneReportsCountChangesOnce(t *testing.T) {
	t.Parallel()
	r := newOctaneRig(t)
	ctx := context.Background()
	w, q := testutil.NewEventID(), testutil.NewEventID()

	// The same worker and stuck request, reported three minutes in a row.
	for i := range 3 {
		r.report(store.NewOctaneReport{
			Workers:    []store.NewOctaneWorker{r.worker(w, store.OctaneBusy)},
			Requests:   []store.NewOctaneRequest{r.stuck(q, w, store.OctaneRunning, time.Duration(i+1)*time.Minute)},
			Saturation: []store.NewOctaneSaturation{{Host: "web-1", At: r.now(), Busy: 1, Total: 1}},
		})
		r.minutes(1)
	}
	got := r.totals()
	if got.Starts != 1 || got.Stuck != 1 || got.Saturated != 3 || got.Busy != 1 || got.Crashes != 0 || got.MaxMemory != 30<<20 {
		t.Errorf("totals = %+v", got)
	}
	workers, _, err := r.st.OctaneWorkers(ctx, store.TelemetryScope{ProjectID: r.shop.ID, Environment: "production"}, store.StatsQuery{Limit: 10})
	if err != nil || len(workers) != 1 || workers[0].Route != "/orders/{order}" || workers[0].DurationMs != 180_000 {
		t.Fatalf("workers = %+v, %v", workers, err)
	}

	// It crashes. A late report that it was running changes nothing.
	crashed := r.worker(w, store.OctaneCrashed)
	crashed.Reason = "memory_limit"
	r.report(store.NewOctaneReport{Workers: []store.NewOctaneWorker{crashed}, Requests: []store.NewOctaneRequest{r.stuck(q, w, store.OctaneCrashed, 4*time.Minute)}})
	for _, state := range []string{store.OctaneBusy, store.OctaneCrashed} {
		r.report(store.NewOctaneReport{Workers: []store.NewOctaneWorker{r.worker(w, state)}, Requests: []store.NewOctaneRequest{r.stuck(q, w, store.OctaneRunning, time.Minute)}})
	}
	if got := r.totals(); got.Crashes != 1 || got.Starts != 1 || got.Stuck != 1 {
		t.Errorf("after the crash: %+v", got)
	}
	if workers, _, _ = r.st.OctaneWorkers(ctx, store.TelemetryScope{}, store.StatsQuery{Limit: 10}); len(workers) != 0 {
		t.Errorf("a crashed worker is still listed: %+v", workers)
	}
	list, err := r.st.OctaneRequests(ctx, store.TelemetryScope{}, store.OutgoingWindow{Days: 7}, store.OctaneKindCrashed, 10)
	if err != nil || len(list) != 1 || list[0].DurationMs != 240_000 || list[0].UserID != "42" {
		t.Errorf("requests = %+v, %v", list, err)
	}
}

func TestOctaneStreamsAndStaleReports(t *testing.T) {
	t.Parallel()
	r := newOctaneRig(t)
	ctx := context.Background()
	w := testutil.NewEventID()
	gone, silent := r.stuck(testutil.NewEventID(), w, store.OctaneClientGone, time.Minute), r.stuck(testutil.NewEventID(), w, store.OctaneRunning, time.Minute)
	gone.Stream, silent.Stream = true, true
	r.report(store.NewOctaneReport{
		Workers: []store.NewOctaneWorker{r.worker(w, store.OctaneBusy)}, Requests: []store.NewOctaneRequest{gone, silent},
		Saturation: []store.NewOctaneSaturation{{Host: "web-1", At: r.now(), Busy: 1, Total: 4}},
	})
	if got := r.totals(); got.Abandoned != 1 || got.Stuck != 2 || got.Saturated != 0 {
		t.Errorf("totals = %+v", got)
	}
	r.minutes(10) // Octane was killed together with the scheduler
	now, err := r.st.OctaneNow(ctx, store.TelemetryScope{})
	if err != nil || now.Hosts != 0 || now.Total != 0 || now.ReportedAt.IsZero() {
		t.Errorf("now = %+v, %v", now, err)
	}
	list, err := r.st.OctaneRequests(ctx, store.TelemetryScope{}, store.OutgoingWindow{Recent: 24 * time.Hour}, store.OctaneKindStreams, 10)
	if err != nil || len(list) != 2 {
		t.Fatalf("streams = %+v, %v", list, err)
	}
	for _, q := range list {
		if q.Lost != (q.End == store.OctaneRunning) {
			t.Errorf("lost = %v for %s", q.Lost, q.End)
		}
	}
	if list, _ = r.st.OctaneRequests(ctx, store.TelemetryScope{}, store.OutgoingWindow{Days: 7}, store.OctaneKindRequests, 10); len(list) != 0 {
		t.Errorf("streams listed as requests: %+v", list)
	}
}

func TestOctaneWorkersSortAndTrend(t *testing.T) {
	t.Parallel()
	r := newOctaneRig(t)
	ctx := context.Background()
	names := map[string]string{}
	worker := func(name, host, state string, requests, memory int64, age time.Duration) store.NewOctaneWorker {
		w := r.worker(testutil.NewEventID(), state)
		names[w.UUID] = name
		w.Host, w.Requests, w.Memory, w.StartedAt = host, requests, memory<<20, r.now().Add(-age)
		return w
	}
	r.report(store.NewOctaneReport{
		Workers: []store.NewOctaneWorker{
			worker("a", "web-1", store.OctaneIdle, 500, 90, 3*time.Minute),
			worker("b", "web-2", store.OctaneBusy, 100, 40, 2*time.Minute),
			worker("c", "web-3", store.OctaneIdle, 900, 60, time.Minute),
		},
		Saturation: []store.NewOctaneSaturation{{Host: "web-2", At: r.now(), Busy: 1, Total: 1}},
	})
	for _, tt := range []struct {
		sort store.StatsSort
		asc  bool
		want string
	}{
		{store.SortState, false, "bac"}, // then by memory
		{"unknown", false, "bac"},
		{store.SortState, true, "acb"},
		{store.SortHost, true, "abc"},
		{store.SortBusiest, false, "cab"},
		{store.SortMemory, false, "acb"},
		{store.SortMemory, true, "bca"},
		{store.SortStarted, false, "cba"},
	} {
		workers, _, err := r.st.OctaneWorkers(ctx, store.TelemetryScope{}, store.StatsQuery{Sort: tt.sort, Asc: tt.asc, Limit: 10})
		got := ""
		for _, w := range workers {
			got += names[w.UUID]
		}
		if err != nil || got != tt.want {
			t.Errorf("sort %s (asc %v) = %s, want %s (%v)", tt.sort, tt.asc, got, tt.want, err)
		}
	}
	if workers, running, err := r.st.OctaneWorkers(ctx, store.TelemetryScope{}, store.StatsQuery{Limit: 1}); err != nil || len(workers) != 1 || running.Workers != 3 {
		t.Errorf("one of three = %d of %+v, %v", len(workers), running, err)
	}

	_, trend, err := r.st.OctaneOverview(ctx, store.TelemetryScope{}, store.OutgoingWindow{Recent: 24 * time.Hour})
	if err != nil || len(trend) != 24 {
		t.Fatalf("trend = %d steps, %v", len(trend), err)
	}
	if last := trend[23]; last.Busy != 1 || last.Saturated != 1 || last.MaxMemory != 90<<20 || last.Reports == 0 || trend[0].Reports != 0 {
		t.Errorf("last step = %+v", last)
	}
}

func TestOctaneLeakIsFlaggedFromSamples(t *testing.T) {
	t.Parallel()
	r := newOctaneRig(t)
	leaky, steady := testutil.NewEventID(), testutil.NewEventID()
	for i := range 12 {
		r.report(store.NewOctaneReport{
			Workers: []store.NewOctaneWorker{r.worker(leaky, store.OctaneIdle), r.worker(steady, store.OctaneIdle)},
			Samples: []store.NewOctaneSample{
				{WorkerUUID: leaky, At: r.now(), Memory: int64(30+i) << 20, Requests: int64(i * 100)},
				{WorkerUUID: steady, At: r.now(), Memory: 30 << 20, Requests: int64(i * 100)},
				{WorkerUUID: testutil.NewEventID(), At: r.now(), Memory: 1, Requests: 1}, // never registered: ignored
			},
		})
		r.minutes(1)
	}
	workers, running, err := r.st.OctaneWorkers(context.Background(), store.TelemetryScope{}, store.StatsQuery{Limit: 10})
	if err != nil || len(workers) != 2 || running != (store.OctaneRunningTotals{Workers: 2, Leaking: 1}) {
		t.Fatalf("workers = %+v, %v", workers, err)
	}
	for _, w := range workers {
		if (w.Leak > 0) != (w.UUID == leaky) || len(w.Trend) != 12 {
			t.Errorf("worker %s: leak %d, %d samples", w.UUID, w.Leak, len(w.Trend))
		}
	}
	r.channel(func(c *store.Channel) { c.OctaneLeak = true })
	r.expect("leak", "[Faultbox] Octane memory keeps climbing in Shop (production): 1 worker on web-1, up to 10.0 MB per 1,000 requests")
}

func TestOctaneAlertsOncePerProblem(t *testing.T) {
	t.Parallel()
	r := newOctaneRig(t)
	r.channel(func(c *store.Channel) { c.OctaneStuck, c.OctaneSaturated, c.OctaneCrashes = true, true, 2 })
	a, b := testutil.NewEventID(), testutil.NewEventID()
	saturated := func(busy int64) []store.NewOctaneSaturation {
		return []store.NewOctaneSaturation{{Host: "web-1", At: r.now(), Busy: busy, Total: 2}}
	}

	r.expect("nothing reported")
	r.report(store.NewOctaneReport{Workers: []store.NewOctaneWorker{r.worker(a, store.OctaneBusy), r.worker(b, store.OctaneBusy)}, Saturation: saturated(2)})
	r.expect("all busy in one report happens")
	r.minutes(1)
	r.report(store.NewOctaneReport{Saturation: saturated(2)})
	r.expect("all busy twice in a row", "[Faultbox] Every Octane worker is busy in Shop (production): 2 of 2 on web-1")
	r.minutes(1)

	q1, q2 := testutil.NewEventID(), testutil.NewEventID()
	r.report(store.NewOctaneReport{Saturation: saturated(2), Requests: []store.NewOctaneRequest{
		r.stuck(q1, a, store.OctaneRunning, 95*time.Second), r.stuck(q2, b, store.OctaneRunning, 40*time.Second),
	}})
	r.expect("two stuck requests on one route", "[Faultbox] /orders/{order} is stuck in Shop (production): 2 requests, the longest for 1m35s")
	r.minutes(1)
	r.report(store.NewOctaneReport{Saturation: saturated(0), Requests: []store.NewOctaneRequest{
		r.stuck(q1, a, store.OctaneCompleted, 2*time.Minute), r.stuck(q2, b, store.OctaneCompleted, time.Minute),
	}})
	r.expect("still within the last reports")
	r.minutes(5)
	r.expect("over")
	r.report(store.NewOctaneReport{Requests: []store.NewOctaneRequest{r.stuck(testutil.NewEventID(), a, store.OctaneRunning, time.Minute)}})
	r.expect("back within the cooldown")
	r.minutes(20)
	r.report(store.NewOctaneReport{Requests: []store.NewOctaneRequest{r.stuck(testutil.NewEventID(), a, store.OctaneRunning, time.Minute)}})
	r.expect("back after the cooldown", "[Faultbox] /orders/{order} is stuck in Shop (production): 1 request, the longest for 1m0s")

	r.report(store.NewOctaneReport{Workers: []store.NewOctaneWorker{r.worker(a, store.OctaneCrashed)}})
	r.expect("one crash is under the limit")
	r.report(store.NewOctaneReport{Workers: []store.NewOctaneWorker{r.worker(b, store.OctaneCrashed)}})
	r.expect("two crashes", "[Faultbox] Octane workers are crashing in Shop (production): 2 in the last hour")
}

func TestOctaneAlertsRespectScopeAndSettings(t *testing.T) {
	t.Parallel()
	r := newOctaneRig(t)
	r.channel(func(c *store.Channel) { c.OctaneStuck, c.Environments = true, []string{"staging"} })
	r.channel(func(c *store.Channel) { c.OctaneStuck, c.OctaneLeak, c.Name = false, true, "Leaks" })
	w := testutil.NewEventID()
	r.report(store.NewOctaneReport{Requests: []store.NewOctaneRequest{r.stuck(testutil.NewEventID(), w, store.OctaneRunning, time.Minute)}})
	r.expect("another environment, or turned off")
	stream := r.stuck(testutil.NewEventID(), w, store.OctaneRunning, time.Minute)
	stream.Stream = true
	r.report(store.NewOctaneReport{Environment: "staging", Requests: []store.NewOctaneRequest{stream}})
	r.expect("its environment", "[Faultbox] A stream on /orders/{order} stays open in Shop (staging): 1 request, the longest for 1m0s")
}

func TestOctaneRetention(t *testing.T) {
	t.Parallel()
	r := newOctaneRig(t)
	ctx := context.Background()
	w := testutil.NewEventID()
	r.report(store.NewOctaneReport{
		Workers:    []store.NewOctaneWorker{r.worker(w, store.OctaneIdle)},
		Samples:    []store.NewOctaneSample{{WorkerUUID: w, At: r.now(), Memory: 1, Requests: 1}},
		Requests:   []store.NewOctaneRequest{r.stuck(testutil.NewEventID(), w, store.OctaneCompleted, time.Minute)},
		Saturation: []store.NewOctaneSaturation{{Host: "web-1", At: r.now(), Busy: 0, Total: 1}},
	})
	sweep := func() map[string]int64 {
		deleted, err := r.st.Sweep(ctx, store.Retention{ShortHours: 48, IssueDays: 30}, store.SweepOptions{Pause: -1})
		if err != nil {
			t.Fatal(err)
		}
		return deleted
	}
	short, long := []string{"octane_workers", "octane_samples", "octane_hosts"}, []string{"octane_requests", "octane_hourly_counts"}
	r.minutes(47 * 60)
	for table, n := range sweep() {
		if n != 0 {
			t.Errorf("%s: %d rows deleted after 47 hours", table, n)
		}
	}
	r.minutes(2 * 60)
	deleted := sweep()
	for _, table := range short {
		if deleted[table] != 1 {
			t.Errorf("%s: %d rows deleted after 49 hours", table, deleted[table])
		}
	}
	r.minutes(30 * 24 * 60)
	for _, table := range long {
		if deleted[table] != 0 {
			t.Errorf("%s: deleted with short-lived data", table)
		}
	}
	deleted = sweep()
	for _, table := range long {
		if deleted[table] < 1 {
			t.Errorf("%s: kept after 32 days", table)
		}
	}
}

func TestOctaneHostsAreCapped(t *testing.T) {
	t.Parallel()
	r := newOctaneRig(t)
	for part := range 2 {
		var o store.NewOctaneReport
		for i := range store.OctaneHostCap {
			o.Saturation = append(o.Saturation, store.NewOctaneSaturation{Host: fmt.Sprintf("pod-%d-%d", part, i), At: r.now(), Busy: 0, Total: 1})
		}
		r.report(o)
	}
	now, err := r.st.OctaneNow(context.Background(), store.TelemetryScope{})
	if err != nil || now.Hosts != store.OctaneHostCap+1 {
		t.Errorf("hosts = %d, %v", now.Hosts, err)
	}
}
