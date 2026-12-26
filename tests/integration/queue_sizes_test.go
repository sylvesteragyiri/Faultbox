package integration

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func num(n int64) *int64 { return &n }

// queueRig reports queue sizes against the Octane rig's clock.
type queueRig struct{ *octaneRig }

func newQueueRig(t *testing.T) *queueRig { return &queueRig{newOctaneRig(t)} }

// size is what a queue holds: waiting jobs, the oldest for so many minutes.
func (r *queueRig) size(queue string, pending, minutes int64) store.NewQueueSize {
	q := store.NewQueueSize{Environment: "production", Connection: "redis", Queue: queue, At: r.now(), Pending: pending, Delayed: num(0), Reserved: num(0)}
	if pending > 0 {
		q.OldestWaitMs = num(minutes * 60_000)
	}
	return q
}

func (r *queueRig) send(sizes ...store.NewQueueSize) {
	r.t.Helper()
	if _, _, err := r.st.IngestTelemetry(context.Background(), r.shop.ID, store.TelemetryBatch{BatchID: testutil.NewEventID(), QueueSizes: sizes}); err != nil {
		r.t.Fatal(err)
	}
}

// next moves on a minute, reports and expects these alerts from two checks.
func (r *queueRig) next(step string, sizes []store.NewQueueSize, want ...string) {
	r.t.Helper()
	r.minutes(1)
	for i := range sizes {
		sizes[i].At = r.now()
	}
	r.send(sizes...)
	r.expectQueues(step, want...)
}

func (r *queueRig) expectQueues(step string, want ...string) {
	r.t.Helper()
	before := len(r.history(store.NotificationFilter{Limit: 100}))
	for range 2 {
		if err := r.n.CheckQueues(context.Background()); err != nil {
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

func (r *queueRig) queues(sc store.TelemetryScope) ([]store.QueueSize, store.QueueSizeTotals) {
	r.t.Helper()
	list, totals, err := r.st.QueueSizes(context.Background(), sc, 200)
	if err != nil {
		r.t.Fatal(err)
	}
	return list, totals
}

func TestQueueSizesKeepTheNewestReport(t *testing.T) {
	t.Parallel()
	r := newQueueRig(t)
	if list, totals := r.queues(store.TelemetryScope{}); len(list) != 0 || totals != (store.QueueSizeTotals{}) {
		t.Fatalf("before any report: %+v, %+v", list, totals)
	}
	old := r.size("default", 9, 9)
	r.minutes(1)
	r.send(r.size("default", 4, 2), r.size("mail", 7, 1))
	r.send(r.size("default", 5, 3)) // the scheduler of a second server
	r.send(old)                     // arrives late
	r.minutes(1)
	sqs := store.NewQueueSize{Environment: "staging", Connection: "sqs", Queue: "default", At: r.now(), Pending: 2}
	r.send(sqs)

	list, totals := r.queues(store.TelemetryScope{})
	if totals.Queues != 3 || totals.Fresh != 3 || totals.Pending != 14 || !totals.ReportedAt.Equal(r.now()) {
		t.Errorf("totals = %+v", totals)
	}
	if len(list) != 3 || list[0].Queue != "default" || list[1].Queue != "mail" || list[2].Connection != "sqs" {
		t.Fatalf("the longest wait should come first: %+v", list)
	}
	if q := list[0]; q.Pending != 5 || *q.OldestWaitMs != 180_000 || fmt.Sprint(q.Trend) != "[9 5]" || !q.Fresh {
		t.Errorf("default = %+v", q)
	}
	if q := list[2]; q.Delayed != nil || q.Reserved != nil || q.OldestWaitMs != nil {
		t.Errorf("what the driver can't tell must stay unknown: %+v", q)
	}
	if list, _ := r.queues(store.TelemetryScope{ProjectID: r.shop.ID, Environment: "staging"}); len(list) != 1 {
		t.Errorf("staging has %d queues", len(list))
	}
	if list, _ := r.queues(store.TelemetryScope{ProjectID: r.shop.ID + 1}); len(list) != 0 {
		t.Errorf("another project has %d queues", len(list))
	}

	r.minutes(4)
	if list, totals := r.queues(store.TelemetryScope{}); totals.Fresh != 0 || totals.Pending != 0 || list[0].Fresh {
		t.Errorf("old reports don't describe the present: %+v", totals)
	}
}

func TestQueuesAreCappedPerProject(t *testing.T) {
	t.Parallel()
	r := newQueueRig(t)
	for part := range 2 {
		var sizes []store.NewQueueSize
		for i := range store.MaxQueues - 10 {
			sizes = append(sizes, r.size(fmt.Sprintf("customer-%d-%d", part, i), 1, 0))
		}
		r.send(sizes...)
	}
	r.minutes(1)
	r.send(r.size("customer-0-0", 8, 0), r.size("one-more", 1, 0))
	list, totals := r.queues(store.TelemetryScope{})
	if totals.Queues != store.MaxQueues || list[0].Pending != 8 {
		t.Errorf("%d queues, the first %+v", totals.Queues, list[0])
	}
}

func TestQueueAlertsUntilRecovered(t *testing.T) {
	t.Parallel()
	r := newQueueRig(t)
	r.channel(func(c *store.Channel) { c.QueueWaitMinutes = 10 })
	one := func(pending, minutes int64) []store.NewQueueSize {
		return []store.NewQueueSize{r.size("webhooks", pending, minutes)}
	}
	raised := "[Faultbox] Jobs on webhooks wait too long in Shop (production): the oldest for "

	r.expectQueues("nothing reported")
	r.next("under", one(500, 9))
	r.next("over once", one(500, 10))
	r.next("over twice", one(520, 11), raised+"11 min")
	r.next("still over", one(530, 12))
	r.minutes(60)
	r.expectQueues("reports stopped: nothing is known, so it hasn't recovered")
	r.next("the first report again", one(0, 0))
	r.next("under twice", one(0, 0), "[Faultbox] Queue webhooks has recovered in Shop (production): 0 jobs waiting")
	r.next("still fine", one(3, 0))

	// The cooldown (10 minutes) counts from the alert, which is long over.
	r.next("over once more", one(9, 70))
	r.next("a new problem", one(9, 71), raised+"1 h 11 min")
	r.next("better", one(0, 0))
	r.next("recovered", one(0, 0), "[Faultbox] Queue webhooks has recovered in Shop (production): 0 jobs waiting")
	r.next("over again", one(1, 30))
	r.next("within the cooldown", one(1, 31))
	for range 5 {
		r.next("still within the cooldown", one(1, 32))
	}
	r.next("after the cooldown", one(1, 40), raised+"40 min")
}

func TestQueueAlertsBySizeScopeAndSettings(t *testing.T) {
	t.Parallel()
	r := newQueueRig(t)
	var id int64
	r.channel(func(c *store.Channel) { c.QueueWaitingJobs = 100 })
	r.channel(func(c *store.Channel) {
		c.Name, c.QueueWaitMinutes, c.Environments = "Staging", 1, []string{"staging"}
	})
	channels, err := r.st.Channels(context.Background())
	if err != nil || len(channels) != 2 {
		t.Fatalf("channels = %v, %v", channels, err)
	}
	id = channels[0].ID
	sqs := func(pending int64) []store.NewQueueSize {
		return []store.NewQueueSize{{Environment: "production", Connection: "sqs", Queue: "default", Pending: pending}, r.size("mail", 99, 500)}
	}
	r.next("a burst", sqs(5000))
	r.next("gone a minute later", sqs(0))
	r.next("filling up", sqs(100))
	r.next("stays", sqs(1234), "[Faultbox] Jobs pile up on default in Shop (production): 1234 jobs waiting")

	rows := r.history(store.NotificationFilter{Limit: 1})
	for _, want := range []string{`"rule":"size"`, `"connection":"sqs"`, `"limit_jobs":100`, `"waiting_jobs":1234`, `"url":"https://errors.example.com/jobs?view=queues"`} {
		if !strings.Contains(rows[0].Payload, want) {
			t.Errorf("payload is missing %s: %s", want, rows[0].Payload)
		}
	}

	// Turned off while it's active: forgotten, without a recovery notice.
	c, err := r.st.Channel(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	c.QueueWaitingJobs, c.OnNewIssue = 0, true
	if err := r.st.UpdateChannel(context.Background(), c, false); err != nil {
		t.Fatal(err)
	}
	r.next("turned off", sqs(0))
	r.next("still off", sqs(0))
	if left, err := r.st.QueueAlerts(context.Background()); err != nil || len(left) != 0 {
		t.Errorf("alerts left = %+v, %v", left, err)
	}
}

func TestQueueSizeRetention(t *testing.T) {
	t.Parallel()
	r := newQueueRig(t)
	r.channel(func(c *store.Channel) { c.QueueWaitMinutes = 1 })
	r.next("over once", []store.NewQueueSize{r.size("gone", 1, 5), r.size("kept", 1, 0)})
	r.next("over twice", []store.NewQueueSize{r.size("gone", 1, 6), r.size("kept", 1, 0)},
		"[Faultbox] Jobs on gone wait too long in Shop (production): the oldest for 6 min")
	r.minutes(49 * 60)
	r.send(r.size("kept", 2, 0))
	deleted, err := r.st.Sweep(context.Background(), store.Retention{ShortHours: 48, IssueDays: 30}, store.SweepOptions{Pause: -1})
	if err != nil || deleted["app_queue_samples"] != 4 || deleted["app_queues"] != 1 {
		t.Errorf("deleted %d samples and %d queues, %v", deleted["app_queue_samples"], deleted["app_queues"], err)
	}
	if list, _ := r.queues(store.TelemetryScope{}); len(list) != 1 || list[0].Queue != "kept" {
		t.Errorf("queues left = %+v", list)
	}
	if alerts, err := r.st.QueueAlerts(context.Background()); err != nil || len(alerts) != 0 {
		t.Errorf("the alert should go with its queue: %+v, %v", alerts, err)
	}
}
