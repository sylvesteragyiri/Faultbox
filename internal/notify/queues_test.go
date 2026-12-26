package notify

import (
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestQueueAlertText(t *testing.T) {
	t.Parallel()
	c := store.Channel{Name: "Ops", QueueWaitMinutes: 10, QueueWaitingJobs: 500}
	level := store.QueueLevel{ProjectID: 1, Environment: "production", Connection: "redis", Queue: "webhooks", Pending: 1200, WaitMs: 90_061_000}
	for name, tt := range map[string]struct {
		rule      store.QueueRule
		recovered bool
		want      []string
	}{
		"wait": {store.QueueRuleWait, false, []string{
			"Jobs on the queue webhooks wait too long in Shop (production).", "Connection:  redis", "Waiting:     1200 jobs", "Oldest wait: 1 d 1 h",
			"Limit:       a wait of 10 min", "Check that a worker", "https://errors.example.com/jobs?view=queues", "when the queue has recovered", `"Ops" channel`,
		}},
		"size":      {store.QueueRuleSize, false, []string{"Jobs pile up on the queue webhooks in Shop (production).", "Limit:       500 jobs waiting"}},
		"recovered": {store.QueueRuleWait, true, []string{"The queue webhooks is back under its limit in Shop (production)."}},
	} {
		got := queueMessage(c, tt.rule, level, tt.recovered, "Shop", "https://errors.example.com/").text()
		for _, want := range tt.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: missing %q in\n%s", name, want, got)
			}
		}
		if tt.recovered && strings.Contains(got, "Check that a worker") {
			t.Errorf("%s: a recovery needs no advice", name)
		}
	}
}

func TestWaitText(t *testing.T) {
	t.Parallel()
	for ms, want := range map[int64]string{0: "0 s", 59_999: "59 s", 60_000: "1 min", 3_600_000: "1 h 0 min", 86_400_000: "1 d 0 h"} {
		if got := waitText(ms); got != want {
			t.Errorf("%d ms: %q, want %q", ms, got, want)
		}
	}
}
