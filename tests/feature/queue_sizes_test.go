package feature

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func queueSizesPayload(sizes ...map[string]any) map[string]any {
	for _, s := range sizes {
		s["timestamp"] = time.Now().UTC().Format(time.RFC3339Nano)
	}
	return map[string]any{"batch_id": testutil.NewEventID(), "environment": "production", "queue_sizes": sizes}
}

func TestQueueSizesReachTheJobsPage(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	a.LoginAdmin()
	if body := a.Get("/jobs").Body; contains(body, `id="queues"`) || !contains(body, "Nothing yet") {
		t.Error("without reports the page shouldn't mention queue sizes")
	}

	// No job has run: with its workers stopped, the app has nothing else to tell.
	resp := a.Post(telemetryPath, key, testutil.MustJSON(t, queueSizesPayload(
		map[string]any{"connection": "redis", "queue": "webhooks", "pending": 1234, "delayed": 7, "reserved": 3, "oldest_wait_ms": 754_321},
		map[string]any{"connection": "sqs", "queue": "mail", "pending": 5},
	)))
	if resp.StatusCode != http.StatusAccepted || !contains(resp.Body, `"count":2`) {
		t.Fatalf("report: %d %s", resp.StatusCode, resp.Body)
	}
	body := a.Get("/jobs").Body
	for _, want := range []string{"2 queues", "1.2K", "12 min 34 s", "jobs waiting now", "webhooks", `title="Connection">redis<`, "Shop · production", "driver or Laravel version", "Nothing yet",
		`href="/jobs?queue=webhooks&amp;view=runs#job-tables"`} {
		if !contains(body, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	if contains(body, "stopped coming in") {
		t.Error("a fresh report isn't a stopped one")
	}
	if !contains(a.Get("/jobs?range=7d").Body, "webhooks") {
		t.Error("the queues should show for every range")
	}

	// The scheduler stops: the last numbers must not pass for the present.
	a.Store().SetClock(func() time.Time { return time.Now().Add(2 * time.Hour) })
	body = a.Get("/jobs").Body
	if !contains(body, "Queue sizes have stopped coming in.") || !contains(body, "No recent report") || contains(body, "12 min 34 s") {
		t.Error("the page should say that no report has come lately")
	}
}

func TestJobsPageAsksForQueueSizes(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	p, _ := testutil.NewProjectKey(t, a.Store(), "Shop")
	if _, _, err := a.Store().IngestTelemetry(t.Context(), p.ID, store.TelemetryBatch{BatchID: testutil.NewEventID(), Jobs: []store.NewJobRun{{
		UUID: testutil.NewEventID(), Environment: "production", JobName: `App\Jobs\Ship`, Kind: "job", Queue: "default", Connection: "redis",
		Outcome: store.JobSucceeded, Attempt: 1, StartedAt: time.Now(),
	}}}); err != nil {
		t.Fatal(err)
	}
	a.LoginAdmin()
	if !contains(a.Get("/jobs").Body, "How many jobs are waiting isn't reported yet") {
		t.Error("an app with an older package should be told how to report queue sizes")
	}
}

func TestQueueSizesAreValidated(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	for field, item := range map[string]map[string]any{
		"queue_sizes[0].pending": {"connection": "redis", "queue": "default"},
		"queue_sizes[0].queue":   {"connection": "redis", "queue": "jane doe hunter2", "pending": 1},
	} {
		resp := a.Post(telemetryPath, key, testutil.MustJSON(t, queueSizesPayload(item)))
		if resp.StatusCode != http.StatusUnprocessableEntity || !contains(resp.Body, field) || contains(resp.Body, "hunter2") {
			t.Errorf("%s: %d %s", field, resp.StatusCode, resp.Body)
		}
	}
}

func TestQueueAlertSettings(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	if body := a.Get("/notifications/channels/new?kind=webhook").Body; !contains(body, `name="queue_wait_minutes" value="15"`) || !contains(body, `name="queue_waiting_jobs" value="0"`) {
		t.Error("a new channel should offer queue alerts, the wait turned on")
	}
	form := url.Values{"kind": {"webhook"}, "name": {"Ops"}, "url": {"https://hooks.example.com/x"}, "enabled": {"1"}, "cooldown": {"30"},
		"queue_wait_minutes": {"20"}, "queue_waiting_jobs": {"5000"}}
	if resp := a.PostForm("/notifications/channels", form, a.CSRF("/notifications/channels/new?kind=webhook")); resp.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	if body := a.Get("/notifications/channels/1").Body; !contains(body, `name="queue_wait_minutes" value="20"`) || !contains(body, `name="queue_waiting_jobs" value="5000"`) {
		t.Error("the settings should be saved")
	}
	if !contains(a.Get("/notifications").Body, "Jobs waiting 20 min, 5K&#43; jobs waiting") {
		t.Error("the channel list should say what it alerts about")
	}
	for value, want := range map[string]string{"soon": "must be a whole number", "-1": "must be between 0 (off)", "10081": "must be between 0 (off)"} {
		form.Set("queue_wait_minutes", value)
		if resp := a.PostForm("/notifications/channels/1", form, a.CSRF("/notifications/channels/1")); !contains(resp.Body, want) {
			t.Errorf("%q should be refused with %q", value, want)
		}
	}
}

func TestJobsPageWithManyQueuesIsFast(t *testing.T) {
	testutil.SpeedTest(t)
	a := testutil.NewApp(t)
	p, _ := testutil.NewProjectKey(t, a.Store(), "Shop")
	if err := testutil.SeedQueueSizes(t.Context(), a.Store(), p.ID, store.MaxQueues, 48*time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := testutil.SeedQueueWorkers(t.Context(), a.Store(), p.ID, store.MaxQueueWorkers, store.MaxQueues); err != nil {
		t.Fatal(err)
	}
	a.LoginAdmin()
	const n = 20
	measure := func(what string, run func()) {
		began := time.Now()
		for range n {
			run()
		}
		each := time.Since(began) / n
		t.Logf("%s: %v on average", what, each)
		if each > 150*time.Millisecond {
			t.Errorf("%s took %v", what, each)
		}
	}
	measure("jobs page", func() {
		if !contains(a.Get("/jobs").Body, "The first 50 of 100 queues") {
			t.Fatal("the queues are missing")
		}
		if !contains(a.Get("/jobs").Body, "The first 50 of 200 workers") {
			t.Fatal("the workers are missing")
		}
	})
	measure("worker check", func() {
		if queues, err := a.Store().WorkerQueues(t.Context(), store.TelemetryScope{}); err != nil || len(queues) != store.MaxQueues {
			t.Fatalf("%d queues, %v", len(queues), err)
		}
	})
	measure("alert check", func() {
		if levels, err := a.Store().QueueLevels(t.Context()); err != nil || len(levels) != store.MaxQueues {
			t.Fatalf("%d levels, %v", len(levels), err)
		}
	})
}
