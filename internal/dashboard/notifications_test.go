package dashboard

import (
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestDeliveryRow(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		n                        store.Notification
		kind, title, detail, url string
	}{
		"issue": {
			store.Notification{IssueID: 7, Trigger: store.TriggerQueueFailure, Subject: "[Faultbox] x", Payload: `{"title":"App\\Jobs\\Sync","environment":"production","project":{"id":1,"name":"Shop"},"issue":{"id":7}}`},
			"failed job", "Sync", "Shop · production", "/issues/7",
		},
		"issue threshold": {
			store.Notification{IssueID: 7, Trigger: store.TriggerThreshold, Payload: `{"title":"TypeError","issue":{"id":7},"threshold":{"count":50,"limit":50,"window_minutes":60}}`},
			"threshold", "TypeError", "50 times in 60 min", "/issues/7",
		},
		"deleted issue": {
			store.Notification{Trigger: store.TriggerNewIssue, Payload: `{"title":"TypeError","issue":{"id":7}}`},
			"new issue", "TypeError", "", "",
		},
		"host": {
			store.Notification{Trigger: store.TriggerThreshold, Subject: "[Faultbox] api.example.com is slow", Payload: `{"title":"t","outgoing":{"host":"api.example.com"}}`},
			"host", "api.example.com is slow", "", "/outgoing/api.example.com",
		},
		"octane": {
			store.Notification{Trigger: store.TriggerThreshold, Subject: "[Faultbox] Every worker is busy", Payload: `{"octane":{"rule":"saturated"}}`},
			"Octane", "Every worker is busy", "", "/octane",
		},
		"queue": {
			store.Notification{Trigger: store.TriggerThreshold, Subject: "[Faultbox] Queue mail has recovered", Payload: `{"queue":{"rule":"wait","recovered":true}}`},
			"queue", "Queue mail has recovered", "", "/jobs?view=queues",
		},
		"no worker": {
			store.Notification{Trigger: store.TriggerThreshold, Subject: "[Faultbox] Queue mail has no worker", Payload: `{"workers":{"queue":"mail"}}`},
			"queue", "Queue mail has no worker", "", "/jobs?view=workers",
		},
		"redis": {
			store.Notification{Trigger: store.TriggerThreshold, Subject: "[Faultbox] Redis is full", Payload: `{"redis_memory":{"server":"main"}}`},
			"Redis", "Redis is full", "", "/redis",
		},
		"postgres": {
			store.Notification{Trigger: store.TriggerThreshold, Subject: "[Faultbox] PostgreSQL is full", Payload: `{"postgres":{"server":"main"}}`},
			"PostgreSQL", "PostgreSQL is full", "", "/postgres",
		},
		"typesense": {
			store.Notification{Trigger: store.TriggerThreshold, Subject: "[Faultbox] Typesense is full", Payload: `{"typesense":{"server":"main"}}`},
			"Typesense", "Typesense is full", "", "/typesense",
		},
		"test":       {store.Notification{Trigger: store.TriggerTest, Subject: "[Faultbox] Test", Payload: `{"title":"Test notification"}`}, "test", "Test", "", ""},
		"unreadable": {store.Notification{IssueID: 7, Trigger: store.TriggerNewIssue, Subject: "Hello", Payload: `{`}, "new issue", "Hello", "", "/issues/7"},
	} {
		if r := newDeliveryRow(tt.n); r.Kind != tt.kind || r.Title != tt.title || r.Detail != tt.detail || r.URL != tt.url {
			t.Errorf("%s: %q %q %q %q", name, r.Kind, r.Title, r.Detail, r.URL)
		}
	}
}

func TestChannelAlerts(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		c    store.Channel
		want string
	}{
		{store.Channel{}, "Monitored servers only"},
		{store.Channel{OnRegression: true}, "Regressions"},
		{store.Channel{ThresholdCount: 50, ThresholdWindow: 60}, "50+ events in 60 min"},
		{store.Channel{OnNewIssue: true, OnQueueFailure: true, OutgoingFailurePercent: 20, OctaneLeak: true}, "New issues, failed jobs, host failing 20%+, Octane"},
		{store.Channel{QueueWaitMinutes: 90, QueueWaitingJobs: 20_000}, "Jobs waiting 1 h 30 min, 20K+ jobs waiting"},
		{store.Channel{QueueNoWorkerMinutes: 5}, "Queue without a worker 5 min"},
	} {
		if got := channelAlerts(tt.c); got != tt.want {
			t.Errorf("%q, want %q", got, tt.want)
		}
	}
}
