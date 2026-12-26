package notify

import (
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestWorkerAlertText(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	c := store.Channel{Name: "Ops", QueueNoWorkerMinutes: 5}
	q := store.WorkerQueue{ProjectID: 1, Environment: "production", Connection: "redis-long", Queue: "long", SeenAt: now.Add(-7 * time.Minute)}

	raised := workersMessage(c, q, false, now, "Shop", "https://errors.example.com/")
	if want := "[Faultbox] Queue long has no worker in Shop (production): none for 7 min"; raised.Subject != want {
		t.Errorf("subject %q, want %q", raised.Subject, want)
	}
	for _, want := range []string{
		"No worker is running for the queue long in Shop (production)", "Connection:  redis-long", "Running:     0 workers", "Last seen:   2026-12-26 11:53 UTC (7 min ago)",
		"Limit:       5 min without a worker", "maintenance mode", "https://errors.example.com/jobs?view=workers", "when a worker is back", `"Ops" channel`,
	} {
		if !strings.Contains(raised.text(), want) {
			t.Errorf("missing %q in\n%s", want, raised.text())
		}
	}
	q.Workers = 2
	got := workersMessage(c, q, true, now, "Shop", "").text()
	if !strings.Contains(got, "The queue long has a worker again in Shop (production).") || !strings.Contains(got, "2 workers") || strings.Contains(got, "Check that") || strings.Contains(got, "Last seen") {
		t.Errorf("recovered:\n%s", got)
	}
}
