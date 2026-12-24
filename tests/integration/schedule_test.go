package integration

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// scheduleRig feeds one app's schedule to a store whose clock it moves.
type scheduleRig struct {
	t       *testing.T
	st      *store.Store
	project int64
	now     time.Time
}

func newScheduleRig(t *testing.T) *scheduleRig {
	t.Helper()
	st := testutil.OpenStore(t)
	p, _ := testutil.NewProjectKey(t, st, "Shop")
	r := &scheduleRig{t: t, st: st, project: p.ID, now: time.Now().UTC().Truncate(time.Hour)}
	st.SetClock(func() time.Time { return r.now })
	return r
}

// hourly describes a task that's next due at the coming full hour.
func (r *scheduleRig) hourly(name string) store.NewScheduledTask {
	return store.NewScheduledTask{Environment: "production", Key: name, Kind: "command", Name: name, Expression: "0 * * * *", Timezone: "UTC",
		NextDueAt: r.now.Truncate(time.Hour).Add(time.Hour)}
}

func (r *scheduleRig) run(name, status string, ms int64) store.NewScheduleRun {
	return store.NewScheduleRun{Task: r.hourly(name), UUID: testutil.NewEventID(), Status: status, DurationMs: ms, StartedAt: r.now}
}

func (r *scheduleRig) send(tasks []store.NewScheduledTask, runs ...store.NewScheduleRun) {
	r.t.Helper()
	if _, _, err := r.st.IngestTelemetry(context.Background(), r.project, store.TelemetryBatch{
		BatchID: testutil.NewEventID(), ScheduledTasks: tasks, ScheduledRuns: runs}); err != nil {
		r.t.Fatalf("ingest schedule: %v", err)
	}
}

// task returns one listed task; ok is false when it isn't listed.
func (r *scheduleRig) task(name string) (store.ScheduledTask, bool) {
	r.t.Helper()
	tasks, err := r.st.ScheduledTasks(context.Background(), store.TelemetryScope{}, 7, store.StatsQuery{Limit: 50})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, task := range tasks {
		if task.Name == name {
			return task, true
		}
	}
	return store.ScheduledTask{}, false
}

func (r *scheduleRig) late() int64 {
	r.t.Helper()
	_, late, err := r.st.ScheduleHealth(context.Background(), store.TelemetryScope{})
	if err != nil {
		r.t.Fatal(err)
	}
	return late
}

func TestScheduledRunsAreStoredAndRolledUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newScheduleRig(t)
	failed := r.run("app:sync", store.ScheduleFailed, 2000)
	exit := 3
	failed.ExitCode, failed.ErrorType, failed.ErrorMessage = &exit, "RuntimeException", "ERP is down"
	skipped := r.run("app:sync", store.ScheduleSkipped, 0)
	skipped.SkipReason = "overlap"
	b := store.TelemetryBatch{BatchID: testutil.NewEventID(), ScheduledTasks: []store.NewScheduledTask{r.hourly("app:monthly")},
		ScheduledRuns: []store.NewScheduleRun{r.run("app:sync", store.ScheduleSucceeded, 40), r.run("app:prune", store.ScheduleSucceeded, 20), failed, skipped}}
	for i, want := range []bool{false, true} { // a retried post counts once
		if dup, _, err := r.st.IngestTelemetry(ctx, r.project, b); err != nil || dup != want {
			t.Fatalf("post %d: dup=%v err=%v", i, dup, err)
		}
	}

	sum, err := r.st.ScheduleSummary(ctx, store.TelemetryScope{ProjectID: r.project}, 30)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Runs() != 3 || sum.Failed != 1 || sum.Skipped != 1 || sum.SuccessPercent() != 66.7 || sum.P95Ms() != 2000 || sum.AvgMs() != 686 {
		t.Errorf("summary = %+v", sum)
	}
	if other, _ := r.st.ScheduleSummary(ctx, store.TelemetryScope{Environment: "staging"}, 30); other.Any() {
		t.Errorf("staging has no runs: %+v", other)
	}
	trend, err := r.st.ScheduleTrend(ctx, store.TelemetryScope{}, 7)
	if err != nil || len(trend) != 7 || trend[6].Errors != 2 || trend[6].QueueFailures != 1 {
		t.Errorf("trend = %+v, %v", trend, err)
	}

	names := func(sort store.StatsSort, search string) string {
		tasks, err := r.st.ScheduledTasks(ctx, store.TelemetryScope{ProjectID: r.project}, 30, store.StatsQuery{Sort: sort, Search: search, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, task := range tasks {
			out = append(out, task.Name)
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		sort         store.StatsSort
		search, want string
	}{
		{store.SortFailing, "", "app:sync app:prune app:monthly"},
		{store.SortBusiest, "", "app:sync app:prune app:monthly"},
		{store.SortSlowest, "", "app:sync app:prune app:monthly"},
		{store.SortNext, "", "app:monthly app:prune app:sync"},
		{store.SortFailing, "MONTH", "app:monthly"},
		{store.SortFailing, "%", ""},
	} {
		if got := names(c.sort, c.search); got != c.want {
			t.Errorf("tasks by %s matching %q = %q, want %q", c.sort, c.search, got, c.want)
		}
	}
	// A skip doesn't replace how the last run ended.
	if task, _ := r.task("app:sync"); task.LastStatus != store.ScheduleFailed || !task.LastRunAt.Equal(r.now) || task.Skipped != 1 {
		t.Errorf("task = %+v", task)
	}
	if task, ok := r.task("app:monthly"); !ok || !task.LastRunAt.IsZero() || task.Any() {
		t.Errorf("a task that never ran is listed without numbers: %+v", task)
	}

	sync, _ := r.task("app:sync")
	for _, c := range []struct {
		filter store.ScheduleRunFilter
		want   int
	}{
		{store.ScheduleRunFilter{}, 4},
		{store.ScheduleRunFilter{ProjectID: r.project, TaskID: sync.ID}, 3},
		{store.ScheduleRunFilter{Status: store.ScheduleSkipped}, 1},
		{store.ScheduleRunFilter{TaskID: sync.ID, Status: store.ScheduleFailed}, 1},
		{store.ScheduleRunFilter{Environment: "staging"}, 0},
		{store.ScheduleRunFilter{Since: r.now.Add(time.Minute)}, 0},
		{store.ScheduleRunFilter{PerPage: 3, Page: 2}, 1},
	} {
		page, err := r.st.ListScheduleRuns(ctx, c.filter)
		if err != nil || len(page.Runs) != c.want {
			t.Errorf("filter %+v: %d runs, %v, want %d", c.filter, len(page.Runs), err, c.want)
		}
	}
	page, _ := r.st.ListScheduleRuns(ctx, store.ScheduleRunFilter{Status: store.ScheduleFailed})
	if run := page.Runs[0]; run.Name != "app:sync" || run.ExitCode != 3 || !run.HasExit || run.ErrorMessage != "ERP is down" {
		t.Errorf("failed run = %+v", run)
	}
	for _, f := range []store.ScheduleRunFilter{{}, {ProjectID: 1}, {ProjectID: 1, Status: "failed"}, {TaskID: 1}, {Status: "failed"}} {
		plan, err := r.st.ExplainScheduleRuns(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		if p := strings.Join(plan, "; "); strings.Contains(p, "SCAN r") && !strings.Contains(p, "USING INDEX") || strings.Contains(p, "TEMP B-TREE") {
			t.Errorf("filter %+v doesn't use an index: %s", f, p)
		}
	}
}

func TestATaskThatDoesNotRunIsLateThenMissed(t *testing.T) {
	t.Parallel()
	r := newScheduleRig(t)
	r.send([]store.NewScheduledTask{r.hourly("app:new")}, r.run("app:sync", store.ScheduleSucceeded, 600_000)) // takes 10 minutes
	due := r.now.Add(time.Hour)

	r.now = due.Add(14 * time.Minute) // within 5 minutes and its longest run
	if r.late() != 0 {
		t.Error("a run that takes 10 minutes isn't late after 14")
	}
	r.now = due.Add(16 * time.Minute)
	if task, _ := r.task("app:sync"); r.late() != 1 || !task.Late {
		t.Errorf("late after 16 minutes: %+v", task)
	}
	if task, _ := r.task("app:new"); task.Late {
		t.Error("a task that never ran gets an hour")
	}
	r.now = due.Add(61 * time.Minute)
	if r.late() != 2 {
		t.Errorf("late = %d, want both", r.late())
	}

	// The scheduler is back: its schedule says when each is due next, so
	// they're no longer late, but the time they missed is kept.
	r.send([]store.NewScheduledTask{r.hourly("app:sync"), r.hourly("app:new")})
	for _, name := range []string{"app:sync", "app:new"} {
		if task, _ := r.task(name); task.Late || !task.MissedAt.Equal(due) {
			t.Errorf("%s: late %v, missed %v, want %v", name, task.Late, task.MissedAt, due)
		}
	}
	// It had run after all, and its report comes late.
	run := r.run("app:sync", store.ScheduleSucceeded, 1000)
	run.StartedAt = due.Add(2 * time.Second)
	run.Task.NextDueAt = due.Add(time.Hour)
	r.send(nil, run)
	if task, _ := r.task("app:sync"); !task.MissedAt.IsZero() || !task.NextDueAt.After(r.now) {
		t.Errorf("a late report clears the miss and doesn't turn back the next time: %+v", task)
	}
}

func TestARunOnTimeOrASkipIsNotAMiss(t *testing.T) {
	t.Parallel()
	r := newScheduleRig(t)
	r.send(nil, r.run("app:sync", store.ScheduleSucceeded, 100))
	for _, status := range []string{store.ScheduleSkipped, store.ScheduleSucceeded, store.ScheduleFailed} {
		r.now = r.now.Truncate(time.Hour).Add(time.Hour + 3*time.Second)
		r.send([]store.NewScheduledTask{r.hourly("app:sync")}, r.run("app:sync", status, 100))
		if task, _ := r.task("app:sync"); task.Late || !task.MissedAt.IsZero() {
			t.Fatalf("after a %s run: %+v", status, task)
		}
	}
}

func TestRemovedTasksLeaveTheSchedule(t *testing.T) {
	t.Parallel()
	r := newScheduleRig(t)
	r.send([]store.NewScheduledTask{r.hourly("app:kept"), r.hourly("app:quiet"), r.hourly("app:ran")}, r.run("app:ran", store.ScheduleSucceeded, 5))
	for range 4 {
		r.now = r.now.Add(time.Hour)
		r.send([]store.NewScheduledTask{r.hourly("app:kept")}, r.run("app:kept", store.ScheduleSucceeded, 5))
	}
	if _, ok := r.task("app:quiet"); ok {
		t.Error("a removed task without runs shouldn't be listed")
	}
	if task, ok := r.task("app:ran"); !ok || !task.Removed || task.Late {
		t.Errorf("a removed task is listed while it has runs, and is never late: %+v", task)
	}
	if tasks, late, _ := r.st.ScheduleHealth(context.Background(), store.TelemetryScope{}); tasks != 1 || late != 0 {
		t.Errorf("%d tasks, %d late, want only app:kept", tasks, late)
	}

	// When the whole scheduler dies nothing is listed: that's late, not removed.
	r.now = r.now.Add(24 * time.Hour)
	if task, _ := r.task("app:kept"); !task.Late || task.Removed {
		t.Errorf("after the scheduler died: %+v", task)
	}
}

func TestScheduledTasksAreCapped(t *testing.T) {
	t.Parallel()
	r := newScheduleRig(t)
	for from := 0; from < store.ScheduleTaskCap; from += 500 {
		var tasks []store.NewScheduledTask
		for i := from; i < from+500; i++ {
			tasks = append(tasks, r.hourly(fmt.Sprintf("app:t%d", i)))
		}
		r.send(tasks)
	}
	r.send([]store.NewScheduledTask{r.hourly("app:listed-too-late")},
		r.run("app:new-1", store.ScheduleSucceeded, 5), r.run("app:new-2", store.ScheduleFailed, 5), r.run("app:t1", store.ScheduleSucceeded, 5))
	tasks, _, err := r.st.ScheduleHealth(context.Background(), store.TelemetryScope{})
	if err != nil || tasks != store.ScheduleTaskCap {
		t.Fatalf("%d tasks, %v", tasks, err)
	}
	if other, ok := r.task(store.ScheduleOtherName); !ok || other.Runs() != 2 {
		t.Errorf("runs past the cap go under %s: %+v", store.ScheduleOtherName, other)
	}
	if known, _ := r.task("app:t1"); known.Runs() != 1 {
		t.Errorf("a known task keeps its runs: %+v", known)
	}
}

func TestSweepDeletesOldScheduledRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newScheduleRig(t)
	today := r.now
	send := func(ago time.Duration, name string, statuses ...string) {
		r.now = today.Add(-ago)
		for _, s := range statuses {
			r.send(nil, r.run(name, s, 5))
		}
	}
	send(40*24*time.Hour, "app:gone", store.ScheduleSucceeded, store.ScheduleFailed)
	send(40*24*time.Hour, "app:sync", store.ScheduleFailed)
	send(72*time.Hour, "app:sync", store.ScheduleSucceeded, store.ScheduleSkipped, store.ScheduleFailed)
	send(0, "app:sync", store.ScheduleSucceeded)

	deleted, err := r.st.Sweep(ctx, store.Retention{ShortHours: 48, IssueDays: 30}, store.SweepOptions{Batch: 2, Pause: -1})
	if err != nil {
		t.Fatal(err)
	}
	if deleted["schedule_runs"] != 5 || deleted["schedule_daily_counts"] != 2 || deleted["scheduled_tasks"] != 1 {
		t.Errorf("deleted = %v", deleted)
	}
	page, _ := r.st.ListScheduleRuns(ctx, store.ScheduleRunFilter{})
	if len(page.Runs) != 2 || page.Runs[0].Status != store.ScheduleSucceeded || page.Runs[1].Status != store.ScheduleFailed {
		t.Errorf("kept = %+v", page.Runs)
	}
	if sum, _ := r.st.ScheduleSummary(ctx, store.TelemetryScope{}, 30); sum.Runs() != 3 {
		t.Errorf("the rollup outlives successful runs: %+v", sum)
	}
}
