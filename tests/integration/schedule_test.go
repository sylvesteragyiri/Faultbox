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
	tasks, _, err := r.st.ScheduledTasks(context.Background(), store.TelemetryScope{}, 7, store.StatsQuery{Limit: 50})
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

	sum, trend, err := r.st.ScheduleOverview(ctx, store.TelemetryScope{ProjectID: r.project}, 30)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Runs() != 3 || sum.Failed != 1 || sum.Skipped != 1 || sum.SuccessPercent() != 66.7 || sum.P95Ms() != 2000 || sum.AvgMs() != 686 {
		t.Errorf("summary = %+v", sum)
	}
	if other, _, _ := r.st.ScheduleOverview(ctx, store.TelemetryScope{Environment: "staging"}, 30); other.Any() {
		t.Errorf("staging has no runs: %+v", other)
	}
	if len(trend) != 30 || trend[29].ScheduleTotals != sum || trend[28].Any() {
		t.Errorf("trend = %+v", trend)
	}

	names := func(sort store.StatsSort, asc bool, search string) string {
		tasks, total, err := r.st.ScheduledTasks(ctx, store.TelemetryScope{ProjectID: r.project}, 30, store.StatsQuery{Sort: sort, Asc: asc, Search: search, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if total != len(tasks) {
			t.Errorf("total = %d of %d tasks", total, len(tasks))
		}
		var out []string
		for _, task := range tasks {
			out = append(out, task.Name)
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		sort         store.StatsSort
		asc          bool
		search, want string
	}{
		{store.SortAttention, false, "", "app:sync app:prune app:monthly"},
		{"nope", false, "", "app:sync app:prune app:monthly"},
		{store.SortTask, true, "", "app:monthly app:prune app:sync"},
		{store.SortTask, false, "", "app:sync app:prune app:monthly"},
		{store.SortBusiest, false, "", "app:sync app:prune app:monthly"},
		{store.SortBusiest, true, "", "app:monthly app:prune app:sync"},
		{store.SortFailing, false, "", "app:sync app:prune app:monthly"},
		{store.SortSkipped, false, "", "app:sync app:prune app:monthly"},
		{store.SortP95, false, "", "app:sync app:prune app:monthly"},
		{store.SortP95, true, "", "app:monthly app:prune app:sync"}, // unknown is least
		{store.SortLastRun, true, "", "app:monthly app:prune app:sync"},
		{store.SortNext, true, "", "app:prune app:sync app:monthly"}, // all due together: the busiest first
		{store.SortAttention, false, "MONTH", "app:monthly"},
		{store.SortAttention, false, "%", ""},
	} {
		if got := names(c.sort, c.asc, c.search); got != c.want {
			t.Errorf("tasks by %s (asc %v) matching %q = %q, want %q", c.sort, c.asc, c.search, got, c.want)
		}
	}
	if few, total, err := r.st.ScheduledTasks(ctx, store.TelemetryScope{}, 30, store.StatsQuery{Limit: 1}); err != nil || len(few) != 1 || total != 3 {
		t.Errorf("a limited list has %d of %d tasks, %v; want 1 of 3", len(few), total, err)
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

	next, err := r.st.ScheduleNext(context.Background(), store.TelemetryScope{}, 10)
	if err != nil || len(next) != 1 || next[0].Name != "app:kept" || next[0].Late {
		t.Errorf("next = %+v, %v; want only app:kept", next, err)
	}

	// When the whole scheduler dies nothing is listed: that's late, not removed.
	r.now = r.now.Add(24 * time.Hour)
	if task, _ := r.task("app:kept"); !task.Late || task.Removed {
		t.Errorf("after the scheduler died: %+v", task)
	}
}

func TestScheduleNextPutsLateTasksFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newScheduleRig(t)
	due := func(name string, in time.Duration) store.NewScheduledTask {
		task := r.hourly(name)
		task.NextDueAt = r.now.Add(in)
		return task
	}
	never := r.hourly("app:never")
	never.NextDueAt = time.Time{}
	// app:new is due longer ago than app:late's run, but gets an hour as it never ran.
	r.send([]store.NewScheduledTask{due("app:tomorrow", 24*time.Hour), due("app:new", -30*time.Minute), due("app:late", -10*time.Minute), due("app:soon", time.Minute), never},
		store.NewScheduleRun{Task: due("app:late", -10*time.Minute), UUID: testutil.NewEventID(), Status: store.ScheduleSucceeded, DurationMs: 5, StartedAt: r.now.Add(-time.Hour)})
	for _, c := range []struct {
		scope store.TelemetryScope
		limit int
		want  string
	}{
		{store.TelemetryScope{}, 10, "app:late app:new app:soon app:tomorrow"},
		{store.TelemetryScope{ProjectID: r.project, Environment: "production"}, 2, "app:late app:new"},
		{store.TelemetryScope{Environment: "staging"}, 10, ""},
	} {
		next, err := r.st.ScheduleNext(ctx, c.scope, c.limit)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, task := range next {
			if task.Late != (task.Name == "app:late") || task.NextDueAt.IsZero() || task.ProjectID != r.project {
				t.Errorf("task = %+v", task)
			}
			names = append(names, task.Name)
		}
		if got := strings.Join(names, " "); got != c.want {
			t.Errorf("next in %+v = %q, want %q", c.scope, got, c.want)
		}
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
	if sum, _, _ := r.st.ScheduleOverview(ctx, store.TelemetryScope{}, 30); sum.Runs() != 3 {
		t.Errorf("the rollup outlives successful runs: %+v", sum)
	}
}
