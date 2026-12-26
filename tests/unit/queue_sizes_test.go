package unit

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
)

func TestQueueSizeValidation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	num := func(n int64) *int64 { return &n }
	valid := func() ingest.QueueSizeItem {
		return ingest.QueueSizeItem{
			Timestamp: now.Format(time.RFC3339), Connection: "redis", Queue: "webhooks",
			Pending: num(3), Delayed: num(0), Reserved: num(1), OldestWaitMs: num(90_000),
		}
	}
	validate := func(items ...ingest.QueueSizeItem) error {
		_, err := ingest.ValidateTelemetry(&ingest.TelemetryBatch{
			BatchID: "01900000-0000-7000-8000-000000000001", Environment: "production", QueueSizes: items,
		}, nil, now)
		return err
	}
	if err := validate(valid()); err != nil {
		t.Fatalf("valid item: %v", err)
	}
	unknown := valid()
	unknown.Delayed, unknown.Reserved, unknown.OldestWaitMs = nil, nil, nil
	if err := validate(unknown); err != nil {
		t.Errorf("a driver that only knows the size: %v", err)
	}
	for field, edit := range map[string]func(*ingest.QueueSizeItem){
		"timestamp":      func(q *ingest.QueueSizeItem) { q.Timestamp = "yesterday" },
		"connection":     func(q *ingest.QueueSizeItem) { q.Connection = "" },
		"queue":          func(q *ingest.QueueSizeItem) { q.Queue = "two words" },
		"pending":        func(q *ingest.QueueSizeItem) { q.Pending = nil },
		"delayed":        func(q *ingest.QueueSizeItem) { q.Delayed = num(-1) },
		"reserved":       func(q *ingest.QueueSizeItem) { q.Reserved = num(2_000_000_000) },
		"oldest_wait_ms": func(q *ingest.QueueSizeItem) { q.OldestWaitMs = num(-5) },
	} {
		q := valid()
		edit(&q)
		if err := validate(valid(), q); err == nil || !strings.Contains(fmt.Sprint(err), "queue_sizes[1]."+field) {
			t.Errorf("%s: %v", field, err)
		}
	}
	if err := validate(make([]ingest.QueueSizeItem, ingest.MaxItemsPerList+1)...); err == nil || !strings.Contains(fmt.Sprint(err), "queue_sizes") {
		t.Errorf("too many items: %v", err)
	}
}
