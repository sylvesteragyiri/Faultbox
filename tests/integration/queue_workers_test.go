package integration

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// workerRig reports queue workers against the Octane rig's clock.
type workerRig struct{ *octaneRig }

func newWorkerRig(t *testing.T) *workerRig { return &workerRig{newOctaneRig(t)} }

// worker is one process of queue:work. Every container has a process 1.
func (r *workerRig) worker(host string, queues ...string) *store.NewQueueWorker {
	return &store.NewQueueWorker{
		UUID: testutil.NewEventID(), Environment: "production", Host: host, PID: 1, Connection: "redis", Queues: queues,
		State: store.WorkerIdle, Memory: 40 << 20, StartedAt: r.now(),
	}
}

func (r *workerRig) send(workers ...*store.NewQueueWorker) {
	r.t.Helper()
	b := store.TelemetryBatch{BatchID: testutil.NewEventID()}
	for _, w := range workers {
		w.At = r.now()
		b.QueueWorkers = append(b.QueueWorkers, *w)
	}
	if _, _, err := r.st.IngestTelemetry(context.Background(), r.shop.ID, b); err != nil {
		r.t.Fatal(err)
	}
}

func (r *workerRig) idle(w *store.NewQueueWorker) {
	w.State, w.Job, w.Timeout = store.WorkerIdle, "", nil
	r.send(w)
}

func (r *workerRig) busy(w *store.NewQueueWorker, timeout time.Duration) {
	w.State, w.Job, w.JobStarted, w.Timeout = store.WorkerBusy, `App\Jobs\ImportOrders`, r.now(), &timeout
	r.send(w)
}

func (r *workerRig) stop(w *store.NewQueueWorker, reason string) {
	w.State, w.Job, w.Timeout, w.Reason = store.WorkerStopped, "", nil, reason
	r.send(w)
}

// expect checks which alerts two checks raise.
func (r *workerRig) expect(step string, want ...string) {
	r.t.Helper()
	before := len(r.history(store.NotificationFilter{Limit: 100}))
	for range 2 {
		if err := r.n.CheckWorkers(context.Background()); err != nil {
			r.t.Fatal(err)
		}
	}
	r.flush()
	rows := r.history(store.NotificationFilter{Limit: 100})
	var got []string
	for _, n := range rows[:len(rows)-before] {
		got = append(got, n.Subject)
	}
	slices.Sort(got)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		r.t.Fatalf("%s: alerts %q, want %q", step, got, want)
	}
}

func (r *workerRig) list(sc store.TelemetryScope) ([]store.QueueWorker, store.QueueWorkerTotals) {
	r.t.Helper()
	list, totals, err := r.st.QueueWorkers(context.Background(), sc, 500)
	if err != nil {
		r.t.Fatal(err)
	}
	return list, totals
}

// counts is how many workers each queue has, such as "default:2 mail:0".
func (r *workerRig) counts() string {
	r.t.Helper()
	queues, err := r.st.WorkerQueues(context.Background(), store.TelemetryScope{ProjectID: r.shop.ID})
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, q := range queues {
		out = append(out, fmt.Sprintf("%s:%d", q.Queue, q.Workers))
	}
	return strings.Join(out, " ")
}

const (
	noWorker   = "[Faultbox] Queue long has no worker in Shop (production): none for "
	workerBack = "[Faultbox] Queue long has a worker again in Shop (production): 1 worker running"
)

func (r *workerRig) watch(minutes int) {
	r.channel(func(c *store.Channel) { c.QueueNoWorkerMinutes = minutes })
	r.minutes(3) // Faultbox has been up for long enough
}

func TestWorkersAreCountedPerQueue(t *testing.T) {
	t.Parallel()
	r := newWorkerRig(t)
	if list, totals := r.list(store.TelemetryScope{}); len(list) != 0 || totals != (store.QueueWorkerTotals{}) || r.counts() != "" {
		t.Fatalf("before any report: %+v, %+v", list, totals)
	}
	// Two copies of one container and one of another, as with --scale queue=2.
	a, b, web := r.worker("a1", "default", "webhooks"), r.worker("b2", "default", "webhooks"), r.worker("c3", "webhooks")
	r.send(a, b, web)
	r.minutes(1)
	r.busy(b, 90*time.Second)
	r.idle(a)
	r.idle(web)
	r.minutes(1)
	list, totals := r.list(store.TelemetryScope{ProjectID: r.shop.ID, Environment: "production"})
	if totals.Running != 3 || totals.Busy != 1 || totals.Ended != 0 || len(list) != 3 {
		t.Fatalf("%+v of %+v", totals, list)
	}
	if w := list[0]; w.Host != "b2" || w.Job != `App\Jobs\ImportOrders` || !w.JobStarted.Equal(r.now().Add(-time.Minute)) || fmt.Sprint(w.Queues) != "[default webhooks]" || !w.Running() {
		t.Errorf("the busy worker should come first: %+v", w)
	}
	if got := r.counts(); got != "default:2 webhooks:3" {
		t.Error(got)
	}
	if list, _ := r.list(store.TelemetryScope{Environment: "staging"}); len(list) != 0 {
		t.Errorf("staging has %d workers", len(list))
	}

	// An old report that arrives late changes nothing.
	r.stop(a, "max_time")
	late := *a
	late.State, late.At = store.WorkerIdle, r.now().Add(-time.Minute)
	if _, _, err := r.st.IngestTelemetry(context.Background(), r.shop.ID, store.TelemetryBatch{BatchID: testutil.NewEventID(), QueueWorkers: []store.NewQueueWorker{late}}); err != nil {
		t.Fatal(err)
	}
	if got := r.counts(); got != "default:1 webhooks:2" {
		t.Error("a stopped worker came back:", got)
	}
}

func TestALongJobIsNotAMissingWorker(t *testing.T) {
	t.Parallel()
	r := newWorkerRig(t)
	r.watch(5)
	w := r.worker("a1", "long")
	r.send(w)
	r.busy(w, time.Hour)
	for range 6 { // it can't report while it works
		r.minutes(10)
		r.expect("an hour-long job")
	}
	if _, totals := r.list(store.TelemetryScope{}); totals.Busy != 1 {
		t.Fatalf("%+v", totals)
	}
	// Past its timeout it can't be running any more.
	r.minutes(4)
	r.expect("killed during the job", noWorker+"1 h 4 min")
	list, totals := r.list(store.TelemetryScope{})
	if totals.Running != 0 || totals.Ended != 1 || !list[0].Silent() {
		t.Errorf("%+v, %+v", totals, list)
	}
	// Without a timeout there is a limit too, a day; an unknown one counts as an hour.
	r.busy(w, 0)
	r.minutes(23 * 60)
	if _, totals := r.list(store.TelemetryScope{}); totals.Busy != 1 {
		t.Error("a job without a timeout may take a day")
	}
	r.minutes(64)
	if _, totals := r.list(store.TelemetryScope{}); totals.Busy != 0 {
		t.Error("but not longer")
	}
	w.State, w.JobStarted, w.Timeout = store.WorkerBusy, r.now(), nil
	r.send(w)
	r.minutes(62)
	if _, totals := r.list(store.TelemetryScope{}); totals.Busy != 1 {
		t.Error("an unknown timeout counts as an hour")
	}
}

func TestRestartsDoNotAlert(t *testing.T) {
	t.Parallel()
	r := newWorkerRig(t)
	r.watch(5)
	for i := range 3 { // --max-time=3600: every hour a new container
		w := r.worker(fmt.Sprintf("host-%d", i), "long")
		for range 60 {
			r.idle(w)
			r.minutes(1)
		}
		r.expect("running")
		r.stop(w, "max_time")
		r.minutes(1)
		r.expect("restarting")
	}
	if list, _ := r.list(store.TelemetryScope{}); len(list) != 0 {
		t.Errorf("workers that stopped normally aren't worth a row: %+v", list)
	}
}

func TestAQueueWithoutWorkersAlertsUntilOneIsBack(t *testing.T) {
	t.Parallel()
	r := newWorkerRig(t)
	r.watch(5)
	r.expect("no worker ever reported")
	a, b := r.worker("a1", "long"), r.worker("b2", "long")
	r.send(a, b)
	r.minutes(1)
	r.stop(a, "interrupted")
	r.idle(b)
	r.minutes(2)
	r.expect("one of two is left")
	r.stop(b, "")
	r.minutes(4)
	r.expect("too early")
	r.minutes(1)
	r.expect("five minutes", noWorker+"5 min")
	payload := r.history(store.NotificationFilter{Limit: 1})[0].Payload
	for _, want := range []string{`"queue":"long"`, `"connection":"redis"`, `"recovered":false`, `"running_workers":0`, `"absent_ms":300000`, `"limit_minutes":5`, `"url":"https://errors.example.com/jobs?view=workers"`} {
		if !strings.Contains(payload, want) {
			t.Errorf("payload is missing %s: %s", want, payload)
		}
	}
	r.minutes(120)
	r.expect("still none: once is enough")

	c := r.worker("c3", "long")
	r.send(c)
	r.expect("back", workerBack)
	r.minutes(4) // killed without a word
	r.expect("silent for less than the limit")
	r.minutes(2)
	r.expect("a new problem", noWorker+"6 min")
	r.idle(c)
	r.expect("it was only cut off", workerBack)
	r.stop(c, "")
	r.minutes(6)
	r.expect("within the cooldown")
	r.minutes(5)
	r.expect("after the cooldown", noWorker+"11 min")

	// Turned off while it's active: forgotten, without a notice.
	channels, err := r.st.Channels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	channel := channels[0]
	channel.QueueNoWorkerMinutes, channel.OnNewIssue = 0, true
	if err := r.st.UpdateChannel(context.Background(), channel, false); err != nil {
		t.Fatal(err)
	}
	r.expect("turned off")
	if left, err := r.st.WorkerAlerts(context.Background()); err != nil || len(left) != 0 {
		t.Errorf("alerts left = %+v, %v", left, err)
	}
}

func TestWorkersThatStopWhenTheQueueIsEmptyAreNotMissed(t *testing.T) {
	t.Parallel()
	r := newWorkerRig(t)
	r.watch(1)
	w := r.worker("cron", "long") // queue:work --stop-when-empty, from cron
	r.send(w)
	r.stop(w, "empty")
	r.minutes(30)
	r.expect("on demand")
	if got := r.counts(); got != "long:0" {
		t.Error(got)
	}
}

func TestWorkerAlertsWaitAfterFaultboxStarts(t *testing.T) {
	t.Parallel()
	r := newWorkerRig(t)
	r.channel(func(c *store.Channel) { c.QueueNoWorkerMinutes = 1 })
	r.stop(r.worker("a1", "long"), "")
	r.minutes(2)
	r.expect("while Faultbox was down no worker could report")
	r.minutes(1)
	r.expect("now they had time to", noWorker+"3 min")
}

func TestARestartedContainerReplacesItsKilledWorker(t *testing.T) {
	t.Parallel()
	r := newWorkerRig(t)
	killed, other := r.worker("a1", "long"), r.worker("b2", "long")
	r.send(killed, other)
	r.busy(killed, time.Hour)
	r.minutes(2)
	r.send(r.worker("a1", "long"), other) // the same host and process ID
	list, totals := r.list(store.TelemetryScope{})
	if totals.Running != 2 || totals.Busy != 0 || totals.Ended != 1 || !list[2].Silent() || list[2].Job == "" {
		t.Errorf("%+v, %+v", totals, list)
	}
	r.minutes(61)
	if list, _ := r.list(store.TelemetryScope{}); slices.ContainsFunc(list, func(w store.QueueWorker) bool { return w.Job != "" }) {
		t.Error("it should be listed for an hour only")
	}
}

func TestWorkersThatEndBadlyAreListed(t *testing.T) {
	t.Parallel()
	r := newWorkerRig(t)
	for i, reason := range []string{"timed_out", "memory", "restart_signal", "max_jobs", ""} {
		w := r.worker(fmt.Sprintf("host-%d", i), "long")
		r.send(w)
		r.stop(w, reason)
	}
	list, totals := r.list(store.TelemetryScope{})
	if len(list) != 2 || totals.Ended != 2 || totals.Running != 0 {
		t.Errorf("%+v, %+v", totals, list)
	}
}

func TestWorkersAndTheirQueuesAreCapped(t *testing.T) {
	t.Parallel()
	r := newWorkerRig(t)
	var workers []*store.NewQueueWorker
	for i := range store.MaxQueueWorkers {
		workers = append(workers, r.worker(fmt.Sprintf("host-%d", i), fmt.Sprintf("queue-%d", i)))
	}
	r.send(workers...)
	r.send(r.worker("one-more", "queue-0"))
	if _, totals := r.list(store.TelemetryScope{}); totals.Running != store.MaxQueueWorkers {
		t.Errorf("%d workers", totals.Running)
	}
	if n := len(strings.Fields(r.counts())); n != store.MaxQueues {
		t.Errorf("%d queues", n)
	}
	r.stop(workers[7], "max_time")
	r.send(r.worker("one-more", "queue-0"))
	list, totals := r.list(store.TelemetryScope{})
	if totals.Running != store.MaxQueueWorkers || !slices.ContainsFunc(list, func(w store.QueueWorker) bool { return w.Host == "one-more" }) {
		t.Errorf("a gone worker should make room: %+v", totals)
	}
}

func TestQueueWorkerRetention(t *testing.T) {
	t.Parallel()
	r := newWorkerRig(t)
	r.watch(5)
	r.send(r.worker("gone", "long"))
	r.minutes(10)
	r.expect("gone", noWorker+"10 min")
	r.minutes(49 * 60)
	kept := r.worker("kept", "default")
	r.send(kept)
	sweep := func() map[string]int64 {
		deleted, err := r.st.Sweep(context.Background(), store.Retention{ShortHours: 48, IssueDays: 30}, store.SweepOptions{Pause: -1})
		if err != nil {
			t.Fatal(err)
		}
		return deleted
	}
	if d := sweep(); d["app_queue_workers"] != 1 || d["app_worker_queues"] != 0 {
		t.Errorf("after two days: %v", d)
	}
	r.minutes(6 * 24 * 60)
	if d := sweep(); d["app_worker_queues"] != 1 {
		t.Errorf("after a week: %v", d)
	}
	if alerts, err := r.st.WorkerAlerts(context.Background()); err != nil || len(alerts) != 0 {
		t.Errorf("the alert should go with its queue: %+v, %v", alerts, err)
	}
	r.idle(kept)
	r.expect("a queue nobody uses any more is forgotten")
}
