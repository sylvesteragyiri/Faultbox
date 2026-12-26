package feature

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func queueWorkersPayload(workers ...map[string]any) map[string]any {
	now := time.Now().UTC()
	for i, w := range workers {
		for k, v := range map[string]any{
			"id": testutil.NewEventID(), "timestamp": now.Format(time.RFC3339Nano), "started_at": now.Add(-2 * time.Hour).Format(time.RFC3339Nano),
			"pid": i + 1, "connection": "redis", "memory": 48 << 20, "jobs": 1234,
		} {
			if _, ok := w[k]; !ok {
				w[k] = v
			}
		}
	}
	return map[string]any{"batch_id": testutil.NewEventID(), "environment": "production", "queue_workers": workers}
}

func TestQueueWorkersReachTheJobsPage(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	a.LoginAdmin()
	if body := a.Get("/jobs?view=workers").Body; !contains(body, "No queue worker has reported yet") || !contains(body, `href="/octane"`) {
		t.Error("the tab should say how to report workers, and where Octane's are")
	}
	sizes := queueSizesPayload(map[string]any{"connection": "redis", "queue": "default", "pending": 3}, map[string]any{"connection": "redis", "queue": "mail", "pending": 9})
	if resp := a.Post(telemetryPath, key, testutil.MustJSON(t, sizes)); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("sizes: %d %s", resp.StatusCode, resp.Body)
	}
	if !contains(a.Get("/jobs?view=queues").Body, "workers don't report yet") {
		t.Error("without a report the number of workers is unknown, not zero")
	}

	started := time.Now().Add(-25*time.Minute - 5*time.Second).UTC().Format(time.RFC3339Nano)
	stopped := map[string]any{"host": "c3", "queues": []string{"default"}, "state": "stopped", "reason": "timed_out"}
	resp := a.Post(telemetryPath, key, testutil.MustJSON(t, queueWorkersPayload(
		map[string]any{"host": "3f9c2a71b0de", "queues": []string{"default", "webhooks"}, "state": "busy", "job": `App\Jobs\ImportOrders`, "job_started_at": started, "timeout": 3600},
		map[string]any{"host": "b2", "queues": []string{"default"}, "state": "idle"},
		stopped,
	)))
	if resp.StatusCode != http.StatusAccepted || !contains(resp.Body, `"count":3`) {
		t.Fatalf("report: %d %s", resp.StatusCode, resp.Body)
	}
	queues := a.Get("/jobs?view=queues").Body
	for _, want := range []string{`<span title="1 busy">2</span>`, `<span class="badge badge-warn">None</span>`, `Queue workers <span class="tab-count">2</span>`} {
		if !contains(queues, want) {
			t.Errorf("the Queues tab is missing %q", want)
		}
	}
	body := a.Get("/jobs?view=workers").Body
	for _, want := range []string{"1 busy", "3f9c2a71b0de", "ImportOrders", "for 25 min", "default, webhooks", "Idle", "48.0 MiB", "1.2K", "2 h", "Job timed out"} {
		if !contains(body, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	if contains(body, "has no worker") {
		t.Error("both workers' queues have one")
	}

	// Later both are silent: one is gone, the other may still run its job.
	a.Store().SetClock(func() time.Time { return time.Now().Add(20 * time.Minute) })
	body = a.Get("/jobs?view=workers").Body
	if !contains(body, `<span class="tab-count">1</span>`) || !contains(body, "Went silent") || contains(body, "has no worker") {
		t.Error("a long job isn't a missing worker")
	}
	a.Store().SetClock(func() time.Time { return time.Now().Add(50 * time.Minute) })
	for _, view := range []string{"jobs", "runs", "queues", "workers"} {
		body = a.Get("/jobs?view=" + view).Body
		if !contains(body, `Queue workers <span class="tab-count">0</span>`) || !contains(body, "Some queues have no worker.") || !contains(body, "last seen") {
			t.Errorf("%s: every tab should say that no worker is left", view)
		}
		if strings.Contains(body, "Show queues</a>") != (view != "queues") {
			t.Errorf("%s: the notice should lead to the queues from the other tabs", view)
		}
	}
}

func TestQueueWorkersAreValidated(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")
	for field, item := range map[string]map[string]any{
		"queue_workers[0].queues": {"host": "a1", "state": "idle"},
		"queue_workers[0].job":    {"host": "a1", "state": "busy", "queues": []string{"default"}, "job": "import with hunter2", "job_started_at": time.Now().UTC().Format(time.RFC3339)},
	} {
		resp := a.Post(telemetryPath, key, testutil.MustJSON(t, queueWorkersPayload(item)))
		if resp.StatusCode != http.StatusUnprocessableEntity || !contains(resp.Body, field) || contains(resp.Body, "hunter2") {
			t.Errorf("%s: %d %s", field, resp.StatusCode, resp.Body)
		}
	}
}

func TestNoWorkerAlertSettings(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	if !contains(a.Get("/notifications/channels/new?kind=webhook").Body, `name="queue_no_worker_minutes" value="5"`) {
		t.Error("a new channel should offer the alert, turned on")
	}
	form := url.Values{"kind": {"webhook"}, "name": {"Ops"}, "url": {"https://hooks.example.com/x"}, "enabled": {"1"}, "cooldown": {"30"}, "queue_no_worker_minutes": {"12"}}
	if resp := a.PostForm("/notifications/channels", form, a.CSRF("/notifications/channels/new?kind=webhook")); resp.StatusCode != http.StatusOK {
		t.Fatalf("it should be enough of a trigger: %d", resp.StatusCode)
	}
	if !contains(a.Get("/notifications/channels/1").Body, `name="queue_no_worker_minutes" value="12"`) {
		t.Error("the setting should be saved")
	}
	if !contains(a.Get("/notifications").Body, "Queue without a worker 12 min") {
		t.Error("the channel list should say what it alerts about")
	}
	for value, want := range map[string]string{"soon": "must be a whole number", "-1": "must be between 0 (off)", "1441": "must be between 0 (off)"} {
		form.Set("queue_no_worker_minutes", value)
		if resp := a.PostForm("/notifications/channels/1", form, a.CSRF("/notifications/channels/1")); !contains(resp.Body, want) {
			t.Errorf("%q should be refused with %q", value, want)
		}
	}
}
