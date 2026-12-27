package integration

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// TestDashboardPerformance seeds a realistic database and times every
// dashboard page against the D15 target (p95 under 300 ms). Opt-in:
//
//	FAULTBOX_SEED=1 go test -run TestDashboardPerformance -v -timeout 30m ./tests/integration/
//	FAULTBOX_SEED=1000000 ...   (number of events; default 200,000)
func TestDashboardPerformance(t *testing.T) {
	if os.Getenv("FAULTBOX_SEED") == "" {
		t.Skip("set FAULTBOX_SEED=1 (or an event count) to run")
	}
	events, _ := strconv.Atoi(os.Getenv("FAULTBOX_SEED"))
	if events < 1000 {
		events = 200_000
	}
	const (
		issues   = 5000
		projects = 3
		target   = 300 * time.Millisecond
		runs     = 20
	)

	cfg := testutil.Config(t)
	cfg.DatabasePath = filepath.Join(t.TempDir(), "seed.db")
	st, err := store.Open(context.Background(), cfg.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	var projectIDs []int64
	for i := range projects {
		p, _ := testutil.NewProjectKey(t, st, fmt.Sprintf("Project %d", i+1))
		projectIDs = append(projectIDs, p.ID)
	}

	start := time.Now()
	rng := rand.New(rand.NewPCG(1, 2))
	zipf := rand.NewZipf(rand.New(rand.NewPCG(3, 4)), 1.1, 1, issues-1) // long tail of issue sizes
	types := []string{"Illuminate\\Database\\QueryException", "ErrorException", "TypeError",
		"Illuminate\\Database\\Eloquent\\ModelNotFoundException", "RuntimeException", "GuzzleHttp\\Exception\\ConnectException",
		"App\\Exceptions\\PaymentFailed", "LogicException"}
	envs := []string{"production", "production", "production", "staging", "local"}
	now := time.Now().UTC()
	batch := make([]store.NewEvent, 0, 2000)
	for n := range events {
		k := int(zipf.Uint64())
		e := newEvent(projectIDs[k%projects], fmt.Sprintf("%064x", k), now.Add(-time.Duration(rng.Int64N(int64(30*24*time.Hour)))))
		e.ExceptionType = types[k%len(types)]
		e.Message = fmt.Sprintf("Something failed in handler %d while processing order", k)
		e.Culprit = fmt.Sprintf("App\\Http\\Controllers\\Controller%d::handle", k%400)
		e.Environment = envs[k%len(envs)]
		e.Release = "r" + strconv.Itoa(k%12)
		e.RequestURL = fmt.Sprintf("https://app.test/orders/%d/items", k%900)
		e.Stacktrace = `{"frames":[{"file":"/var/www/app/Http/Controllers/OrderController.php","line":42,"function":"store","class":"App\\Http\\Controllers\\OrderController"},{"file":"/var/www/vendor/laravel/framework/src/Illuminate/Routing/Controller.php","line":54,"function":"callAction"}]}`
		e.RequestContext = `{"url":"` + e.RequestURL + `","method":"POST","status_code":500,"headers":{"User-Agent":"Mozilla/5.0"}}`
		if k%10 == 0 {
			e.Category = store.CategoryQueue
			e.Job = &store.NewQueueFailure{Kind: "terminal", Name: fmt.Sprintf("App\\Jobs\\Job%d", k%50), Queue: "default"}
		}
		batch = append(batch, e)
		if len(batch) == cap(batch) || n == events-1 {
			if _, err := st.IngestBatch(context.Background(), batch); err != nil {
				t.Fatal(err)
			}
			batch = batch[:0]
		}
	}
	seeded := time.Since(start)
	seedTelemetry(t, st, projectIDs, now, events/10)
	seedAlerts(t, st, projectIDs[0], now, min(5000, events/10))
	seedCache(t, st, projectIDs[0], now)
	seedOutgoing(t, st, projectIDs[0], now)
	seedRequests(t, st, projectIDs[0], now)
	seedQueries(t, st, projectIDs[0], now)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(cfg.DatabasePath)
	t.Logf("seeded %d events into %d issues in %v (%.0f events/s); database %.0f MB",
		events, issues, seeded.Round(time.Second), float64(events)/seeded.Seconds(), float64(fi.Size())/1e6)

	a := testutil.NewAppWithConfig(t, cfg)
	a.LoginAdmin()
	big, err := a.Store().ListIssues(context.Background(), store.IssueFilter{Sort: store.SortCount, Category: store.CategoryAll, PerPage: 1})
	if err != nil || len(big.Issues) == 0 {
		t.Fatal(err)
	}
	bigID := strconv.FormatInt(big.Issues[0].ID, 10)

	pages := []string{
		"/",
		"/projects",
		"/projects/1",
		"/issues",
		"/issues?sort=count",
		"/issues?sort=first_seen&status=all",
		"/issues?category=queue_failure&status=all",
		"/issues?project=" + strconv.FormatInt(projectIDs[0], 10),
		"/issues?env=staging",
		"/issues?release=r5",
		"/issues?type=TypeError",
		"/issues?range=24h",
		"/issues?q=Controller12",
		"/issues?q=orders%2F5",
		"/issues?page=40",
		"/issues/" + bigID,
		"/issues/" + bigID + "?events=200",
		"/queue-failures",
		"/queue-failures?project=" + strconv.FormatInt(projectIDs[0], 10),
		"/queue-failures/jobs",
		"/queue-failures/jobs?kind=all&page=40",
		"/queue-failures/jobs?queue=default",
		"/queue-failures/jobs?job=" + url.QueryEscape(`App\Jobs\Job7`),
		"/jobs",
		"/jobs?sort=slowest&q=job1",
		"/jobs?sort=p95_wait",
		"/jobs?page=3",
		"/jobs?view=runs",
		"/jobs?view=queues",
		"/jobs?view=workers",
		"/schedule",
		"/schedule?sort=next&q=task",
		"/schedule?sort=p95",
		"/schedule?view=runs&status=failed",
		"/commands",
		"/commands?runs=failed",
		"/commands?sort=last_run&q=task-1&runs=all",
		"/app-notifications",
		"/app-notifications?project=" + strconv.FormatInt(projectIDs[0], 10),
		"/app-notifications?sort=name&q=mail",
		"/mail",
		"/mail?runs=failed&sort=rate&q=mail1",
		"/notifications",
		"/notifications?status=failed&page=5",
		"/notifications?channel=1&page=20",
		"/notifications/channels/1",
		"/settings",
		"/users",
		"/audit",
		"/audit?show=failed",
		"/cache",
		"/cache?range=7d&sort=misses",
		"/cache?page=10",
		"/cache?sort=hit_rate&store=redis&q=section1",
		"/redis",
		"/outgoing",
		"/outgoing?range=1h",
		"/outgoing?range=24h",
		"/outgoing?range=24h&sort=p95&q=host1",
		"/outgoing?sort=host&dir=desc",
		"/outgoing?range=24h&page=2",
		"/outgoing/host1.example.com",
		"/outgoing/host1.example.com?range=24h&kind=failed",
		"/requests",
		"/requests?range=1h",
		"/requests?range=24h",
		"/requests?sort=busiest",
		"/requests?sort=slowest&q=section1",
		"/requests?sort=p95",
		"/requests?sort=route&dir=desc",
		"/requests?page=40",
		"/requests/route?method=GET&route=" + url.QueryEscape("/admin/section1/{record}/edit"),
		"/queries",
		"/queries?range=1h",
		"/queries?range=24h",
		"/queries?sort=p95",
		"/queries?sort=query&dir=desc",
		"/queries?connection=mysql&sort=avg",
		"/queries?repeated=1&q=section1",
		"/queries?page=20",
		"/queries?view=sources",
		"/queries?view=sources&page=20",
		"/queries/1",
		"/requests/examples/1",
		"/jobs/runs/1",
	}
	var failed []string
	for _, path := range pages {
		var times []time.Duration
		for range runs {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, a.Server.URL+path, nil)
			t0 := time.Now()
			resp := testutil.Do(t, a.Client, req)
			times = append(times, time.Since(t0))
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s: status %d", path, resp.StatusCode)
			}
		}
		slices.Sort(times)
		p50, p95 := times[len(times)/2], times[len(times)*95/100]
		t.Logf("%-48s p50 %6.1f ms  p95 %6.1f ms", path, ms(p50), ms(p95))
		if p95 > target {
			failed = append(failed, path)
		}
	}
	if len(failed) > 0 {
		t.Fatalf("pages over the %v p95 target: %v", target, failed)
	}
}

// seedCache stores cache totals at the key pattern cap, on every one of 30
// days in two environments and two cache stores.
func seedCache(t *testing.T, st *store.Store, projectID int64, now time.Time) {
	t.Helper()
	for d := range 30 {
		b := store.TelemetryBatch{BatchID: testutil.NewEventID()}
		for k := range store.CacheKeyCap {
			b.Cache = append(b.Cache, store.NewCacheCount{
				Environment: []string{"production", "staging"}[k%2], Store: []string{"redis", "file"}[k/2%2], Key: fmt.Sprintf("section%d:*:record%d", k%40, k/2),
				Hits: int64(k * 7), Misses: int64(k % 300), Writes: int64(k % 300), Deletes: int64(k % 9), Failures: int64(k % 50 / 49), At: now.AddDate(0, 0, -d),
			})
		}
		if _, _, err := st.IngestTelemetry(context.Background(), projectID, b); err != nil {
			t.Fatal(err)
		}
	}
}

// seedOutgoing stores outgoing calls at the host cap: every host busy in
// every 5 minutes of the last 48 hours and on every one of 30 days, with a
// day's worth of samples each.
func seedOutgoing(t *testing.T, st *store.Store, projectID int64, now time.Time) {
	t.Helper()
	post := func(at time.Time, samples int) {
		b := store.TelemetryBatch{BatchID: testutil.NewEventID()}
		for h := range store.OutgoingHostCap {
			host := fmt.Sprintf("host%d.example.com", h)
			c := outgoingCount(host, int64(20+h), int64(40+h), at)
			c.ServerError = int64(h % 5)
			c.Buckets[9] += c.ServerError
			b.Outgoing = append(b.Outgoing, c)
			for i := range samples {
				outcome := store.OutgoingOK
				if i%2 == 0 {
					outcome = store.OutgoingServerError
				}
				c := outgoingCall(host, outcome, at)
				c.CorrelationID = fmt.Sprintf("production-%d-%d", now.Sub(at)/(24*time.Hour), h)
				b.OutgoingSamples = append(b.OutgoingSamples, c)
			}
		}
		if _, _, err := st.IngestTelemetry(context.Background(), projectID, b); err != nil {
			t.Fatal(err)
		}
	}
	for at := now.Add(-48 * time.Hour); at.Before(now); at = at.Add(store.OutgoingPeriod) {
		post(at, 0)
	}
	for d := range 30 {
		post(now.AddDate(0, 0, -d), 2*store.OutgoingSampleCap)
	}
}

// seedRequests stores requests at the route cap: every route busy on every
// one of 30 days in two environments, the whole app in every minute of the
// last 48 hours, and a full set of examples a day.
func seedRequests(t *testing.T, st *store.Store, projectID int64, now time.Time) {
	t.Helper()
	post := func(b store.TelemetryBatch) {
		b.BatchID = testutil.NewEventID()
		if _, _, err := st.IngestTelemetry(context.Background(), projectID, b); err != nil {
			t.Fatal(err)
		}
	}
	for _, env := range []string{"production", "staging"} {
		for d := range 30 {
			for from := 0; from < store.RequestRouteCap; from += 250 {
				var b store.TelemetryBatch
				for i := from; i < from+250; i++ {
					c := routeCount(fmt.Sprintf("/admin/section%d/{record}/edit", i), int64(20+i%700), int64(40+i), now.AddDate(0, 0, -d))
					c.Environment, c.ServerError = env, int64(i%5)
					c.D[9] = c.ServerError
					b.Requests = append(b.Requests, c)
					s := exampleRequest(c.Route, store.RequestKinds[i%3], c.At)
					s.CorrelationID, s.Breakdown = fmt.Sprintf("%s-%d-%d", env, d, i), fullBreakdown()
					b.RequestSamples = append(b.RequestSamples, s)
				}
				post(b)
			}
		}
		var b store.TelemetryBatch
		for at := now.Add(-48 * time.Hour); at.Before(now); at = at.Add(time.Minute) {
			b.RequestMinutes = append(b.RequestMinutes, store.NewRequestMinute{Environment: env, At: at, RequestCounts: requestTotal(50, 80)})
		}
		post(b)
	}
}

// seedQueries stores queries at the shape and source caps on every one of 30
// days in two environments, three connections in every minute of the last 48
// hours, and a full set of examples a day.
func seedQueries(t *testing.T, st *store.Store, projectID int64, now time.Time) {
	t.Helper()
	post := func(b store.TelemetryBatch) {
		b.BatchID = testutil.NewEventID()
		if _, _, err := st.IngestTelemetry(context.Background(), projectID, b); err != nil {
			t.Fatal(err)
		}
	}
	columns := strings.Repeat("`orders`.`a_longer_column_name`, ", 12)
	for _, env := range []string{"production", "staging"} {
		for d := range 30 {
			for from := 0; from < store.QueryShapeCap; from += 250 {
				var b store.TelemetryBatch
				for i := from; i < from+250; i++ {
					at := now.AddDate(0, 0, -d)
					c := shapeCount(fmt.Sprintf("select %s`id` from `section%d` where `id` = ? limit ?", columns, i), int64(20+i%700), int64(200+i*90), at)
					c.Environment, c.Repeated, c.MaxRepeats = env, 1+int64(i%5), 30
					b.Queries = append(b.Queries, c)
					src := sourceCount("request", fmt.Sprintf("GET /admin/section%d/{record}/edit", i), 20, int64(40+i), at)
					src.Environment = env
					b.QuerySources = append(b.QuerySources, src)
					s := exampleQuery(c.SQL, store.QueryKinds[i%2], at)
					s.CorrelationID = fmt.Sprintf("%s-%d-%d", env, d, i) // that of an example in seedRequests
					b.QuerySamples = append(b.QuerySamples, s)
				}
				post(b)
			}
		}
		for _, connection := range []string{"mysql", "mysql::read", "tenant"} {
			var b store.TelemetryBatch
			for at := now.Add(-48 * time.Hour); at.Before(now); at = at.Add(time.Minute) {
				b.QueryMinutes = append(b.QueryMinutes, store.NewQueryMinute{Environment: env, Connection: connection, At: at, QueryCounts: queryTotal(500, 800)})
			}
			post(b)
		}
	}
}

// fullBreakdown is as large as the SDK sends them.
func fullBreakdown() *store.TimeBreakdown {
	n, us := int64(40), int64(400_000)
	b := &store.TimeBreakdown{Action: `App\Http\Controllers\RecordController@edit`, Queries: &n, QueryUs: &us, Calls: &n, CallUs: &us}
	for i := range 5 {
		b.Parts = append(b.Parts,
			store.BreakdownPart{Kind: store.PartQuery, Connection: "mysql", SQL: strings.Repeat("select `a_column` ", 55), Times: 8, Us: us / 5, StartUs: &us, Origin: "app/Models/Record.php:42"},
			store.BreakdownPart{Kind: store.PartCall, Method: "GET", Host: fmt.Sprintf("host%d.example.com", i), Path: "/v1/*", Times: 8, Us: us / 5, StartUs: &us, Origin: "app/Services/Api.php:88"})
	}
	return b
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// seedAlerts stores a channel's n deliveries over 30 days, a quarter failed.
func seedAlerts(t *testing.T, st *store.Store, projectID int64, now time.Time, n int) {
	t.Helper()
	ctx := context.Background()
	id, err := st.CreateChannel(ctx, store.Channel{Name: "Ops", Kind: store.ChannelWebhook, Enabled: true, Config: store.ChannelConfig{URL: "https://hooks.example.com/x"}, OnNewIssue: true, Cooldown: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer st.SetClock(time.Now)
	for i := range n {
		at := now.Add(-time.Duration(n-i) * 29 * 24 * time.Hour / time.Duration(n))
		st.SetClock(func() time.Time { return at })
		alert, err := st.InsertNotification(ctx, store.Notification{ChannelID: id, IssueID: int64(i%50 + 1), ProjectID: projectID, Trigger: store.TriggerNewIssue,
			Subject: "[Faultbox] New issue", Payload: `{"title":"RuntimeException","issue":{"id":1,"message":"` + strings.Repeat("x", 500) + `"}}`})
		if err != nil {
			t.Fatal(err)
		}
		if i%4 == 0 {
			err = st.MarkNotificationFailed(ctx, alert, 6, "webhook answered 503 Service Unavailable")
		} else {
			err = st.MarkNotificationSent(ctx, alert, 1)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// seedTelemetry stores n each of job runs, commands, notifications and mail
// over 30 days, a quarter of them failed, and a day of checks for 10 Redis
// servers.
func seedTelemetry(t *testing.T, st *store.Store, projectIDs []int64, now time.Time, n int) {
	t.Helper()
	ctx := context.Background()
	const size = 500
	for from := 0; from < n; from += size {
		b := store.TelemetryBatch{BatchID: testutil.NewEventID()}
		for i := from; i < min(from+size, n); i++ {
			at := now.Add(-time.Duration(i) * 29 * 24 * time.Hour / time.Duration(n))
			failed, message := i%4 == 0, fmt.Sprintf("Connection %d refused", i%97)
			job := jobRun(fmt.Sprintf(`App\Jobs\Job%d`, i%200), store.JobSucceeded, int64(i%5000), at)
			cmd := store.NewCommandRun{UUID: testutil.NewEventID(), Environment: "production", Command: fmt.Sprintf("app:task-%d", i%80), DurationMs: int64(i % 9000), StartedAt: at}
			note := store.NewAppNotification{UUID: testutil.NewEventID(), Environment: "production", Notification: fmt.Sprintf(`App\Notifications\Note%d`, i%60), Channel: "slack", Notifiable: "User", OccurredAt: at}
			mail := store.NewAppMail{UUID: testutil.NewEventID(), Environment: "production", Mailable: fmt.Sprintf(`App\Mail\Mail%d`, i%60), Mailer: "smtp", Recipients: 1, OccurredAt: at}
			if failed {
				job.Outcome = store.JobFailed
				cmd.ExitCode, cmd.ErrorType, cmd.ErrorMessage = 1, "Exception", message
				note.Failed, note.ErrorType, note.ErrorMessage = true, "Exception", message
				mail.Failed, mail.ErrorType, mail.ErrorMessage = true, "Exception", message
			}
			if failed || job.DurationMs >= 1000 {
				job.Breakdown = fullBreakdown()
			}
			b.Jobs, b.Commands = append(b.Jobs, job), append(b.Commands, cmd)
			task := store.NewScheduledTask{Environment: "production", Key: fmt.Sprintf("task-%d", i%200), Kind: "command", Name: fmt.Sprintf("app:task-%d", i%200), Expression: "* * * * *", Timezone: "UTC", NextDueAt: at.Add(time.Minute)}
			run := store.NewScheduleRun{Task: task, UUID: testutil.NewEventID(), Status: store.ScheduleSucceeded, DurationMs: int64(i % 9000), StartedAt: at}
			if failed {
				run.Status, run.ErrorType, run.ErrorMessage = store.ScheduleFailed, "Exception", message
			}
			b.ScheduledRuns = append(b.ScheduledRuns, run)
			b.Notifications, b.Mails = append(b.Notifications, note), append(b.Mails, mail)
		}
		if _, _, err := st.IngestTelemetry(ctx, projectIDs[from/size%len(projectIDs)], b); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 10 {
		id, err := st.SaveRedisTarget(ctx, store.RedisTarget{Name: fmt.Sprintf("redis-%d", i), Endpoint: []byte("sealed"), Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		for m := 24 * 60; m >= 0; m -= 5 {
			if err := st.RecordRedisCheck(ctx, store.RedisSample{TargetID: id, SampledAt: now.Add(-time.Duration(m) * time.Minute), UsedMemory: int64(m), MaxMemory: 2000}, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
}
