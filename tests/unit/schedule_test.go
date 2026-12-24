package unit

import (
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func scheduledTask(mod func(*ingest.ScheduledTask)) ingest.ScheduledTask {
	it := ingest.ScheduledTask{
		Key: strings.Repeat("ab", 16), Kind: "command", Name: "app:sync", Description: "Sync the ERP", Expression: "0 * * * *",
		Timezone: "Africa/Accra", NextDueAt: now.Add(time.Hour).Format(time.RFC3339Nano),
	}
	if mod != nil {
		mod(&it)
	}
	return it
}

func scheduledRun(mod func(*ingest.ScheduledRun)) ingest.ScheduledRun {
	ms, exit := int64(1200), 0
	it := ingest.ScheduledRun{ID: "0192f3a4-5b6c-7d8e-9f01-23456789abcd", Task: scheduledTask(nil), Status: "succeeded",
		ExitCode: &exit, DurationMs: &ms, StartedAt: now.Add(-time.Minute).Format(time.RFC3339Nano)}
	if mod != nil {
		mod(&it)
	}
	return it
}

func scheduleBatch(tasks []ingest.ScheduledTask, runs ...ingest.ScheduledRun) *ingest.TelemetryBatch {
	return &ingest.TelemetryBatch{BatchID: "0192f3a4-5b6c-7d8e-9f01-aaaaaaaaaaaa", Environment: "Production", Release: "1.2", ScheduledTasks: tasks, ScheduledRuns: runs}
}

func TestValidateScheduledTasks(t *testing.T) {
	t.Parallel()
	out, err := ingest.ValidateTelemetry(scheduleBatch(
		[]ingest.ScheduledTask{
			scheduledTask(nil),
			scheduledTask(func(it *ingest.ScheduledTask) {
				it.Kind, it.Name, it.Description, it.NextDueAt, it.RepeatSeconds = "job", `\App\Jobs\Prune`, "Report for jane@example.com", "", 10
			}),
		},
		scheduledRun(nil),
		scheduledRun(func(it *ingest.ScheduledRun) {
			it.Status, it.SkipReason, it.ExitCode = "skipped", "overlap", nil
		}),
		scheduledRun(func(it *ingest.ScheduledRun) {
			it.Status, it.Error = "failed", &ingest.ItemError{Type: "RuntimeException", Message: strings.Repeat("x", 2000)}
		}),
	), nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if task := out.ScheduledTasks[0]; task.Environment != "production" || task.Name != "app:sync" || !task.NextDueAt.Equal(now.Add(time.Hour)) {
		t.Errorf("task = %+v", task)
	}
	if task := out.ScheduledTasks[1]; task.Name != `App\Jobs\Prune` || task.Description != "Report for [redacted]" || !task.NextDueAt.IsZero() || task.RepeatSeconds != 10 {
		t.Errorf("normalized task = %+v", task)
	}
	if r := out.ScheduledRuns[0]; r.Release != "1.2" || r.DurationMs != 1200 || *r.ExitCode != 0 || r.Task.Environment != "production" {
		t.Errorf("run = %+v", r)
	}
	if r := out.ScheduledRuns[1]; r.Status != store.ScheduleSkipped || r.SkipReason != "overlap" {
		t.Errorf("skip = %+v", r)
	}
	if r := out.ScheduledRuns[2]; r.ErrorType != "RuntimeException" || len(r.ErrorMessage) > 1010 {
		t.Errorf("failed run's message is %d bytes", len(r.ErrorMessage))
	}
}

func TestValidateScheduledTasksRejectsBadFields(t *testing.T) {
	t.Parallel()
	neg, exit := int64(-1), 300
	_, err := ingest.ValidateTelemetry(scheduleBatch(
		[]ingest.ScheduledTask{
			scheduledTask(func(it *ingest.ScheduledTask) { it.Key = "app:sync --token=abc" }),
			scheduledTask(func(it *ingest.ScheduledTask) { it.Kind = "cron" }),
			scheduledTask(func(it *ingest.ScheduledTask) { it.Name = "app:sync --token=abc" }),
			scheduledTask(func(it *ingest.ScheduledTask) { it.Expression = "" }),
			scheduledTask(func(it *ingest.ScheduledTask) { it.Timezone = "<b>" }),
			scheduledTask(func(it *ingest.ScheduledTask) { it.NextDueAt = now.AddDate(20, 0, 0).Format(time.RFC3339) }),
			scheduledTask(func(it *ingest.ScheduledTask) { it.RepeatSeconds = 60 }),
			scheduledTask(func(it *ingest.ScheduledTask) { it.Description = "a\nb" }),
		},
		scheduledRun(func(it *ingest.ScheduledRun) { it.ID = "x" }),
		scheduledRun(func(it *ingest.ScheduledRun) { it.Status = "released" }),
		scheduledRun(func(it *ingest.ScheduledRun) { it.DurationMs = nil }),
		scheduledRun(func(it *ingest.ScheduledRun) { it.DurationMs = &neg }),
		scheduledRun(func(it *ingest.ScheduledRun) { it.ExitCode = &exit }),
		scheduledRun(func(it *ingest.ScheduledRun) { it.StartedAt = now.Add(-48 * time.Hour).Format(time.RFC3339) }),
		scheduledRun(func(it *ingest.ScheduledRun) { it.Status, it.SkipReason = "skipped", "because" }),
		scheduledRun(func(it *ingest.ScheduledRun) { it.Task.Name = "" }),
	), nil, now)
	fields := fieldErrors(t, err)
	for _, want := range []string{
		"scheduled_tasks[0].key", "scheduled_tasks[1].kind", "scheduled_tasks[2].name", "scheduled_tasks[3].expression",
		"scheduled_tasks[4].timezone", "scheduled_tasks[5].next_due_at", "scheduled_tasks[6].repeat_seconds", "scheduled_tasks[7].description",
		"scheduled_runs[0].id", "scheduled_runs[1].status", "scheduled_runs[2].duration_ms", "scheduled_runs[3].duration_ms",
		"scheduled_runs[4].exit_code", "scheduled_runs[5].started_at", "scheduled_runs[6].skip_reason", "scheduled_runs[7].task.name",
	} {
		if _, ok := fields[want]; !ok {
			t.Errorf("no error for %s (got %v)", want, fields)
		}
	}
	if _, err := ingest.ValidateTelemetry(scheduleBatch(make([]ingest.ScheduledTask, ingest.MaxItemsPerList+1)), nil, now); fieldErrors(t, err)["scheduled_tasks"] == "" {
		t.Error("more than 500 tasks in one batch should be rejected")
	}
}
