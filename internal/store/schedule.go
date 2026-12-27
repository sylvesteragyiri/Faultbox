package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Scheduled tasks (M9): what is on each app's schedule, every run and skip,
// and a daily rollup per task that the dashboard reads. The app works out
// when a task is next due, so the server never parses a cron expression: a
// task is late once that time has passed and nothing was heard of it.

// What can become of a task that's due.
const (
	ScheduleSucceeded = "succeeded"
	ScheduleFailed    = "failed"
	ScheduleSkipped   = "skipped" // a condition, a pause, or its last run was still going
)

// ScheduleStatuses lists every status, for validation and filters.
var ScheduleStatuses = []string{ScheduleSucceeded, ScheduleFailed, ScheduleSkipped}

// ScheduleKinds lists what a task can run: an artisan command, a queue job
// it dispatches, a closure or method, or a shell command.
var ScheduleKinds = []string{"command", "job", "call", "exec"}

const (
	// ScheduleTaskCap bounds the tasks kept per project and environment. Past
	// it, runs of new ones are counted under ScheduleOtherName.
	ScheduleTaskCap = 1000
	// ScheduleOtherName is the task that stands for all those past the cap.
	ScheduleOtherName = "(other)"

	// A task is late when it was due this long ago, plus its longest run: a
	// result is only sent when the run ends. One that has never run gets
	// longer, as nobody knows how long it takes.
	scheduleGrace         = 5 * time.Minute
	scheduleFirstRunGrace = time.Hour

	// The app lists its schedule every hour. A task that's been missing from
	// it for this long was removed.
	scheduleRemovedAfter = 3 * time.Hour
)

// NewScheduledTask is a task as the app describes it.
type NewScheduledTask struct {
	Environment   string
	Key           string
	Kind          string
	Name          string
	Description   string
	Expression    string
	RepeatSeconds int
	Timezone      string
	NextDueAt     time.Time // zero when it never comes round
}

// NewScheduleRun is one run or skip of a task.
type NewScheduleRun struct {
	Task         NewScheduledTask
	UUID         string
	Release      string
	Status       string
	SkipReason   string
	ExitCode     *int
	DurationMs   int64
	ErrorType    string
	ErrorMessage string
	StartedAt    time.Time
}

// scheduleState is a stored task while a batch is applied to it. Times are
// in milliseconds, 0 for none.
type scheduleState struct {
	def                              NewScheduledTask
	id                               int64
	nextDue, missed, lastRun, listed int64
	longestMs                        int64
	lastStatus                       string
	touched                          bool
}

// lateAfter is when a due task counts as late.
func (t *scheduleState) lateAfter(due int64) int64 {
	if t.lastRun == 0 {
		return due + scheduleFirstRunGrace.Milliseconds()
	}
	return due + scheduleGrace.Milliseconds() + t.longestMs
}

// report applies the app's description of a task, made at the given time.
// When that is long after the task was due, it missed that time.
func (t *scheduleState) report(def NewScheduledTask, at int64) {
	t.def, t.touched = def, true
	next := int64(0)
	if !def.NextDueAt.IsZero() {
		next = def.NextDueAt.UnixMilli()
	}
	if t.nextDue != 0 && at > t.lateAfter(t.nextDue) {
		t.missed = t.nextDue
	}
	// Reports can arrive out of order: a long run's comes after later ones.
	if next == 0 || next > t.nextDue {
		t.nextDue = next
	}
}

type scheduleDayKey struct {
	day int64
	key string
}

type scheduleDay struct {
	succeeded, failed, skipped int64
	totalMs, maxMs             int64
	d                          [jobBuckets]int64
}

var scheduleRollupUpsert = func() string {
	var cols, vals, sets []string
	for i := range jobBuckets {
		c := "d" + strconv.Itoa(i)
		cols, vals, sets = append(cols, c), append(vals, "?"), append(sets, c+" = "+c+" + excluded."+c)
	}
	return `INSERT INTO schedule_daily_counts (day, task_id, project_id, environment, succeeded, failed, skipped, total_ms, max_ms, ` + strings.Join(cols, ", ") + `)
	        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ` + strings.Join(vals, ", ") + `)
	        ON CONFLICT (day, task_id) DO UPDATE SET succeeded = succeeded + excluded.succeeded, failed = failed + excluded.failed,
	          skipped = skipped + excluded.skipped, total_ms = total_ms + excluded.total_ms, max_ms = MAX(max_ms, excluded.max_ms), ` + strings.Join(sets, ", ")
}()

// ingestSchedule stores a batch's schedule and runs. All of a batch comes
// from one environment, so its tasks are read with one query.
func ingestSchedule(ctx context.Context, tx *sql.Tx, projectID, now int64, listed []NewScheduledTask, runs []NewScheduleRun) error {
	if len(listed) == 0 && len(runs) == 0 {
		return nil
	}
	env := ""
	if len(listed) > 0 {
		env = listed[0].Environment
	} else {
		env = runs[0].Task.Environment
	}
	tasks, err := loadSchedule(ctx, tx, projectID, env)
	if err != nil {
		return fmt.Errorf("load scheduled tasks: %w", err)
	}
	var order []string // new and changed tasks, in the order they came
	find := func(def NewScheduledTask) *scheduleState {
		t := tasks[def.Key]
		if t == nil {
			if len(tasks) >= ScheduleTaskCap {
				return nil
			}
			t = &scheduleState{}
			tasks[def.Key] = t
		}
		if !t.touched {
			order = append(order, def.Key)
		}
		return t
	}

	days := map[scheduleDayKey]*scheduleDay{}
	var dayOrder []scheduleDayKey
	keys := make([]string, len(runs)) // each run's task
	for i, r := range runs {
		def := r.Task
		t := find(def)
		if t == nil {
			def = NewScheduledTask{Environment: env, Key: ScheduleOtherName, Kind: "call", Name: ScheduleOtherName, Timezone: "UTC"}
			if t = tasks[def.Key]; t == nil {
				t = &scheduleState{}
				tasks[def.Key] = t
			}
			if !t.touched {
				order = append(order, def.Key)
			}
		}
		keys[i] = def.Key
		started := r.StartedAt.UnixMilli()
		// This may be the late report of a run that was taken for missed.
		if t.missed != 0 && started >= t.missed && started <= t.lateAfter(t.missed) {
			t.missed = 0
		}
		t.report(def, started)

		k := scheduleDayKey{started / dayMs, def.Key}
		d := days[k]
		if d == nil {
			d = &scheduleDay{}
			days[k] = d
			dayOrder = append(dayOrder, k)
		}
		if r.Status == ScheduleSkipped {
			d.skipped++
			continue
		}
		if r.Status == ScheduleSucceeded {
			d.succeeded++
		} else {
			d.failed++
		}
		d.totalMs += r.DurationMs
		d.maxMs = max(d.maxMs, r.DurationMs)
		d.d[jobBucket(r.DurationMs)]++
		t.longestMs = max(r.DurationMs, t.longestMs*9/10)
		if started >= t.lastRun {
			t.lastRun, t.lastStatus = started, r.Status
		}
	}
	for _, def := range listed {
		if t := find(def); t != nil {
			t.report(def, now)
			t.listed = now
		}
	}

	if err := saveSchedule(ctx, tx, projectID, now, tasks, order); err != nil {
		return err
	}
	insert, err := tx.PrepareContext(ctx,
		`INSERT INTO schedule_runs (project_id, task_id, uuid, environment, release, status, skip_reason, exit_code, duration_ms, error_type, error_message, started_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = insert.Close() }()
	for i, r := range runs {
		if _, err := insert.ExecContext(ctx, projectID, tasks[keys[i]].id, r.UUID, env, nullString(r.Release), r.Status, r.SkipReason,
			nullInt(r.ExitCode), r.DurationMs, nullString(r.ErrorType), nullString(r.ErrorMessage), r.StartedAt.UnixMilli()); err != nil {
			return fmt.Errorf("insert schedule run %s: %w", r.UUID, err)
		}
	}
	for _, k := range dayOrder {
		d := days[k]
		args := []any{k.day, tasks[k.key].id, projectID, env, d.succeeded, d.failed, d.skipped, d.totalMs, d.maxMs}
		for _, n := range d.d {
			args = append(args, n)
		}
		if _, err := tx.ExecContext(ctx, scheduleRollupUpsert, args...); err != nil {
			return fmt.Errorf("schedule rollup: %w", err)
		}
	}
	return nil
}

func loadSchedule(ctx context.Context, tx *sql.Tx, projectID int64, env string) (map[string]*scheduleState, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT id, task_key, COALESCE(next_due_at, 0), COALESCE(missed_at, 0), COALESCE(last_run_at, 0), listed_at, longest_ms, last_status
		   FROM scheduled_tasks WHERE project_id = ? AND environment = ?`, projectID, env)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]*scheduleState{}
	for rows.Next() {
		var (
			t   scheduleState
			key string
		)
		if err := rows.Scan(&t.id, &key, &t.nextDue, &t.missed, &t.lastRun, &t.listed, &t.longestMs, &t.lastStatus); err != nil {
			return nil, err
		}
		out[key] = &t
	}
	return out, rows.Err()
}

// saveSchedule writes the touched tasks and fills in the IDs of new ones.
func saveSchedule(ctx context.Context, tx *sql.Tx, projectID, now int64, tasks map[string]*scheduleState, order []string) error {
	upsert, err := tx.PrepareContext(ctx,
		`INSERT INTO scheduled_tasks (project_id, environment, task_key, kind, name, description, expression, repeat_seconds, timezone,
		                              next_due_at, missed_at, longest_ms, last_run_at, last_status, listed_at, seen_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, 0), NULLIF(?, 0), ?, NULLIF(?, 0), ?, ?, ?)
		 ON CONFLICT (project_id, environment, task_key) DO UPDATE SET kind = excluded.kind, name = excluded.name,
		   description = excluded.description, expression = excluded.expression, repeat_seconds = excluded.repeat_seconds,
		   timezone = excluded.timezone, next_due_at = excluded.next_due_at, missed_at = excluded.missed_at,
		   longest_ms = excluded.longest_ms, last_run_at = excluded.last_run_at, last_status = excluded.last_status,
		   listed_at = excluded.listed_at, seen_at = excluded.seen_at
		 RETURNING id`)
	if err != nil {
		return err
	}
	defer func() { _ = upsert.Close() }()
	for _, key := range order {
		t := tasks[key]
		if err := upsert.QueryRowContext(ctx, projectID, t.def.Environment, key, t.def.Kind, t.def.Name, t.def.Description, t.def.Expression,
			t.def.RepeatSeconds, t.def.Timezone, t.nextDue, t.missed, t.longestMs, t.lastRun, t.lastStatus, t.listed, now).Scan(&t.id); err != nil {
			return fmt.Errorf("save scheduled task %s: %w", t.def.Name, err)
		}
	}
	return nil
}

// ---- rollup reads ----

// ScheduleTotals are the rollup's counters over a window. Skips aren't runs.
type ScheduleTotals struct {
	Succeeded int64
	Failed    int64
	Skipped   int64
	TotalMs   int64
	MaxMs     int64
	D         [jobBuckets]int64
}

// Runs counts the runs, however they ended.
func (t ScheduleTotals) Runs() int64 { return t.Succeeded + t.Failed }

// Any reports whether there is anything to show.
func (t ScheduleTotals) Any() bool { return t.Runs()+t.Skipped > 0 }

// SuccessPercent is Succeeded as a percentage of Runs, to one decimal.
func (t ScheduleTotals) SuccessPercent() float64 { return percent1(t.Succeeded, t.Runs()) }

// AvgMs is the mean run time.
func (t ScheduleTotals) AvgMs() int64 { return t.TotalMs / max(1, t.Runs()) }

// P95Ms is the approximate 95th percentile run time.
func (t ScheduleTotals) P95Ms() int64 { return bucketPercentile(t.D, t.Runs(), 95, t.MaxMs) }

func (t *ScheduleTotals) dest() []any {
	d := []any{&t.Succeeded, &t.Failed, &t.Skipped, &t.TotalMs, &t.MaxMs}
	for i := range t.D {
		d = append(d, &t.D[i])
	}
	return d
}

// scheduleTotalsSelect sums every counter of the rollup, aliased c, in
// ScheduleTotals.dest order.
var scheduleTotalsSelect = func() string {
	cols := []string{"COALESCE(SUM(c.succeeded), 0)", "COALESCE(SUM(c.failed), 0)", "COALESCE(SUM(c.skipped), 0)",
		"COALESCE(SUM(c.total_ms), 0)", "COALESCE(MAX(c.max_ms), 0)"}
	for i := range jobBuckets {
		cols = append(cols, "COALESCE(SUM(c.d"+strconv.Itoa(i)+"), 0)")
	}
	return strings.Join(cols, ", ")
}()

func (t *ScheduleTotals) add(o ScheduleTotals) {
	t.Succeeded += o.Succeeded
	t.Failed += o.Failed
	t.Skipped += o.Skipped
	t.TotalMs += o.TotalMs
	t.MaxMs = max(t.MaxMs, o.MaxMs)
	for i := range t.D {
		t.D[i] += o.D[i]
	}
}

// ScheduleDay is one day's runs and skips.
type ScheduleDay struct {
	Day time.Time
	ScheduleTotals
}

// ScheduleOverview totals the last `days` days, in all and per day, oldest
// first.
func (s *Store) ScheduleOverview(ctx context.Context, sc TelemetryScope, days int) (ScheduleTotals, []ScheduleDay, error) {
	var sum ScheduleTotals
	first := s.firstDay(days)
	where, args := sc.whereOn("c.", "day", first)
	query := `SELECT c.day, ` + scheduleTotalsSelect + ` FROM schedule_daily_counts c` + where + ` GROUP BY c.day` //nolint:gosec // G202: built from constants
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return sum, nil, err
	}
	defer func() { _ = rows.Close() }()
	trend := make([]ScheduleDay, days)
	for i := range trend {
		trend[i].Day = time.UnixMilli((first + int64(i)) * dayMs).UTC()
	}
	for rows.Next() {
		var (
			day int64
			t   ScheduleTotals
		)
		if err := rows.Scan(append([]any{&day}, t.dest()...)...); err != nil {
			return sum, nil, err
		}
		sum.add(t)
		// An app whose clock is ahead can report a day that hasn't started.
		if i := min(day-first, int64(days)-1); i >= 0 {
			trend[i].add(t)
		}
	}
	return sum, trend, rows.Err()
}

// ---- tasks ----

// scheduleTasksCTE names every task in scope with its state: removed when
// the app no longer lists it, late when it's past due. It must agree with
// scheduleState.lateAfter.
func (s *Store) scheduleTasksCTE(sc TelemetryScope) (string, []any) {
	where, args := sc.whereOn("t.", "id", 0) // every ID is above 0
	now := s.nowMs()
	return `WITH latest AS (
	    SELECT project_id, environment, MAX(listed_at) AS listed_at FROM scheduled_tasks GROUP BY project_id, environment
	  ), listed AS (
	    SELECT t.*, (t.listed_at > 0 AND t.listed_at < l.listed_at - ?) AS removed
	      FROM scheduled_tasks t JOIN latest l ON l.project_id = t.project_id AND l.environment = t.environment` + where + `
	  ), tasks AS (
	    SELECT *, (NOT removed AND next_due_at IS NOT NULL
	               AND next_due_at + IIF(last_run_at IS NULL, ?, ? + longest_ms) < ?) AS late FROM listed
	  ) `, append(append([]any{scheduleRemovedAfter.Milliseconds()}, args...),
			scheduleFirstRunGrace.Milliseconds(), scheduleGrace.Milliseconds(), now)
}

// ScheduleHealth counts the tasks on the schedule, and those that should
// have run by now but didn't.
func (s *Store) ScheduleHealth(ctx context.Context, sc TelemetryScope) (tasks, late int64, err error) {
	cte, args := s.scheduleTasksCTE(sc)
	err = s.reader.QueryRowContext(ctx, cte+`SELECT COUNT(*), COALESCE(SUM(late), 0) FROM tasks WHERE NOT removed AND name != '`+ScheduleOtherName+`'`, args...).Scan(&tasks, &late) //nolint:gosec // G202: built from constants
	return tasks, late, err
}

// ScheduleNext lists the tasks due soonest, which puts the late ones first.
// Their totals are left out.
func (s *Store) ScheduleNext(ctx context.Context, sc TelemetryScope, limit int) ([]ScheduledTask, error) {
	cte, args := s.scheduleTasksCTE(sc)
	query := cte + `SELECT id, project_id, environment, kind, name, description, next_due_at, late` + //nolint:gosec // G202: built from constants
		` FROM tasks WHERE NOT removed AND next_due_at IS NOT NULL ORDER BY late DESC, next_due_at, name, id LIMIT ?`
	rows, err := s.reader.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ScheduledTask
	for rows.Next() {
		var (
			t    ScheduledTask
			next int64
		)
		if err := rows.Scan(&t.ID, &t.ProjectID, &t.Environment, &t.Kind, &t.Name, &t.Description, &next, &t.Late); err != nil {
			return nil, err
		}
		t.NextDueAt = fromMs(next)
		out = append(out, t)
	}
	return out, rows.Err()
}

// ScheduledTask is a task with its totals over a window.
type ScheduledTask struct {
	ScheduleTotals
	ID            int64
	ProjectID     int64
	Environment   string
	Kind          string
	Name          string
	Description   string
	Expression    string
	RepeatSeconds int
	Timezone      string
	NextDueAt     time.Time // zero when it never comes round
	MissedAt      time.Time // zero, or when it last was due and didn't run
	LastRunAt     time.Time // zero when it never ran
	LastStatus    string
	Late          bool
	Removed       bool
}

// Orders of the tasks table besides those it shares with other tables.
const (
	SortAttention StatsSort = "attention" // late tasks, then the most failures
	SortTask      StatsSort = "task"
	SortSkipped   StatsSort = "skipped"
)

var scheduleOrders = map[StatsSort]string{
	SortAttention: `t.late * 1000000000000 + COALESCE(SUM(c.failed), 0)`,
	SortTask:      `LOWER(IIF(t.kind = 'call' AND t.description != '', t.description, t.name))`, // the name the page shows
	SortBusiest:   `COALESCE(SUM(c.succeeded + c.failed), 0)`,
	SortFailing:   `COALESCE(SUM(c.failed), 0)`,
	SortSkipped:   `COALESCE(SUM(c.skipped), 0)`,
	SortP95:       `CASE WHEN SUM(c.succeeded + c.failed) > 0 THEN ` + p95SQL("c.d", JobBucketBounds[:], `SUM(c.succeeded + c.failed)`, `MAX(c.max_ms)`) + ` ELSE -1 END`, // unknown is least
	SortLastRun:   `t.last_run_at`,
	SortNext:      `t.next_due_at`,
}

// ScheduledTasks lists the schedule, by default what needs attention first,
// and counts all the tasks that match. Removed tasks are listed as long as
// the window has runs of theirs.
func (s *Store) ScheduledTasks(ctx context.Context, sc TelemetryScope, days int, q StatsQuery) ([]ScheduledTask, int, error) {
	cte, args := s.scheduleTasksCTE(sc)
	args = append(args, s.firstDay(days))
	match, args := q.search(args, "t.name", "t.description")
	order := q.order(scheduleOrders, SortAttention)
	if q.Sort == SortNext { // those that aren't coming go last, either way
		order = `t.removed OR t.next_due_at IS NULL, ` + order
	}
	rows, err := s.reader.QueryContext(ctx, cte+ //nolint:gosec // G202: built from constants
		`SELECT COUNT(*) OVER (), t.id, t.project_id, t.environment, t.kind, t.name, t.description, t.expression, t.repeat_seconds, t.timezone,
		        t.next_due_at, t.missed_at, t.last_run_at, t.last_status, t.late, t.removed, `+scheduleTotalsSelect+`
		   FROM tasks t LEFT JOIN schedule_daily_counts c ON c.task_id = t.id AND c.day >= ?
		  WHERE 1 = 1`+match+`
		  GROUP BY t.id HAVING NOT t.removed OR COUNT(c.day) > 0
		  ORDER BY `+order+`, t.removed, COALESCE(SUM(c.succeeded), 0) DESC, t.name, t.id LIMIT ? OFFSET ?`, append(args, q.Limit, q.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var (
		out   []ScheduledTask
		total int
	)
	for rows.Next() {
		var (
			t                 ScheduledTask
			next, missed, ran sql.NullInt64
		)
		if err := rows.Scan(append([]any{&total, &t.ID, &t.ProjectID, &t.Environment, &t.Kind, &t.Name, &t.Description, &t.Expression, &t.RepeatSeconds,
			&t.Timezone, &next, &missed, &ran, &t.LastStatus, &t.Late, &t.Removed}, t.dest()...)...); err != nil {
			return nil, 0, err
		}
		t.NextDueAt, t.MissedAt, t.LastRunAt = fromNullMs(next), fromNullMs(missed), fromNullMs(ran)
		out = append(out, t)
	}
	return out, total, rows.Err()
}

// ScheduleChoice is a task the runs list can be filtered by.
type ScheduleChoice struct {
	ID          int64
	Kind        string
	Name        string
	Description string
}

// ScheduleChoices lists the tasks in scope by name, and always the selected one.
func (s *Store) ScheduleChoices(ctx context.Context, sc TelemetryScope, selected int64) ([]ScheduleChoice, error) {
	where, args := sc.where("id", 0)
	rows, err := s.reader.QueryContext(ctx, `SELECT id, kind, name, description FROM scheduled_tasks`+where+ //nolint:gosec // G202: built from constants
		` ORDER BY id != ?, name, description, id LIMIT 200`, append(args, selected)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ScheduleChoice
	for rows.Next() {
		var c ScheduleChoice
		if err := rows.Scan(&c.ID, &c.Kind, &c.Name, &c.Description); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---- runs ----

// ScheduleRunFilter selects runs for the list. Zero values mean "any".
type ScheduleRunFilter struct {
	ProjectID   int64
	Environment string
	TaskID      int64
	Status      string
	Since       time.Time
	Page        int
	PerPage     int
}

func (f *ScheduleRunFilter) normalize() {
	if f.PerPage <= 0 || f.PerPage > 100 {
		f.PerPage = 25
	}
	f.Page = max(1, min(f.Page, MaxIssuePage))
}

// ScheduleRun is one stored run or skip, with its task.
type ScheduleRun struct {
	ID           int64
	ProjectID    int64
	TaskID       int64
	Environment  string
	Release      string
	Status       string
	SkipReason   string
	ExitCode     int
	HasExit      bool
	DurationMs   int64
	ErrorType    string
	ErrorMessage string
	StartedAt    time.Time
	Kind         string
	Name         string
	Description  string
}

// ScheduleRunPage is one page of runs.
type ScheduleRunPage struct {
	Runs    []ScheduleRun
	Page    int
	PerPage int
	HasNext bool
}

func scheduleRunQuery(f ScheduleRunFilter) (string, []any) {
	where, args := []string{"1 = 1"}, []any{}
	add := func(clause string, a any) { where, args = append(where, clause), append(args, a) }
	if f.ProjectID > 0 {
		add("r.project_id = ?", f.ProjectID)
	}
	if f.Environment != "" {
		add("r.environment = ?", f.Environment)
	}
	if f.TaskID > 0 {
		add("r.task_id = ?", f.TaskID)
	}
	if f.Status != "" {
		add("r.status = ?", f.Status)
	}
	if !f.Since.IsZero() {
		add("r.started_at >= ?", f.Since.UnixMilli())
	}
	return `SELECT r.id, r.project_id, r.task_id, r.environment, COALESCE(r.release, ''), r.status, r.skip_reason, r.exit_code, r.duration_ms,
	               COALESCE(r.error_type, ''), COALESCE(r.error_message, ''), r.started_at, t.kind, t.name, t.description
	          FROM schedule_runs r CROSS JOIN scheduled_tasks t ON t.id = r.task_id
	         WHERE ` + strings.Join(where, " AND ") + ` ORDER BY r.started_at DESC, r.id DESC LIMIT ? OFFSET ?`,
		append(args, f.PerPage+1, (f.Page-1)*f.PerPage)
}

// ListScheduleRuns returns one page of runs and skips, newest first.
func (s *Store) ListScheduleRuns(ctx context.Context, f ScheduleRunFilter) (ScheduleRunPage, error) {
	f.normalize()
	query, args := scheduleRunQuery(f)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return ScheduleRunPage{}, err
	}
	defer func() { _ = rows.Close() }()
	page := ScheduleRunPage{Page: f.Page, PerPage: f.PerPage}
	for rows.Next() {
		var (
			r       ScheduleRun
			exit    sql.NullInt64
			started int64
		)
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.TaskID, &r.Environment, &r.Release, &r.Status, &r.SkipReason, &exit, &r.DurationMs,
			&r.ErrorType, &r.ErrorMessage, &started, &r.Kind, &r.Name, &r.Description); err != nil {
			return ScheduleRunPage{}, err
		}
		r.ExitCode, r.HasExit, r.StartedAt = int(exit.Int64), exit.Valid, fromMs(started)
		page.Runs = append(page.Runs, r)
	}
	if err := rows.Err(); err != nil {
		return ScheduleRunPage{}, err
	}
	if len(page.Runs) > f.PerPage {
		page.Runs, page.HasNext = page.Runs[:f.PerPage], true
	}
	return page, nil
}

// ExplainScheduleRuns returns SQLite's query plan for a filter, for tests.
func (s *Store) ExplainScheduleRuns(ctx context.Context, f ScheduleRunFilter) ([]string, error) {
	f.normalize()
	query, args := scheduleRunQuery(f)
	return s.explain(ctx, query, args...)
}
