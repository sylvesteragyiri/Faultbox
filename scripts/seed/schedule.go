package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Scheduled task demo data: each project's schedule and its runs, stored
// through the real validation and ingest code. The Billing Worker's
// scheduler was down for a night, so it missed some; the Marketing Site's
// stopped yesterday, so its tasks are late.

// scheduleSpec is one task. It runs every `every`, `offset` into it; weeks
// start on Monday.
type scheduleSpec struct {
	kind, name, description string
	expression              string
	every, offset           time.Duration
	durationMs              float64 // typical run time
	failRate, overlapRate   float64
	exitCode                int
	errType, errMsg         string
}

const day = 24 * time.Hour

// scheduleFor follows the order of projects.
var scheduleFor = [][]scheduleSpec{
	{ // Shop API
		{kind: "command", name: "app:sync-inventory", description: "Sync stock levels with the ERP", expression: "0 * * * *", every: time.Hour, durationMs: 4200, failRate: 0.04, exitCode: 1},
		{kind: "command", name: "app:send-abandoned-cart-reminders", expression: "0 */6 * * *", every: 6 * time.Hour, durationMs: 1800},
		{kind: "command", name: "app:prune-carts", expression: "0 0 * * *", every: day, durationMs: 950},
		{kind: "command", name: "model:prune", expression: "0 0 * * *", every: day, durationMs: 3100},
		{kind: "job", name: `App\Jobs\GenerateInvoicePdf`, expression: "30 */2 * * *", every: 2 * time.Hour, offset: 30 * time.Minute, durationMs: 14},
		{kind: "call", name: "Closure", description: "Refresh exchange rates", expression: "*/5 * * * *", every: 5 * time.Minute, durationMs: 380, failRate: 0.01, overlapRate: 0.03,
			errType: `Illuminate\Http\Client\ConnectionException`, errMsg: "cURL error 28: Operation timed out after 5001 milliseconds"},
	},
	{ // Billing Worker
		{kind: "job", name: `App\Jobs\ChargeSubscription`, expression: "0 6 * * *", every: day, offset: 6 * time.Hour, durationMs: 45},
		{kind: "command", name: "billing:charge-due", description: "Charge the subscriptions due today", expression: "0 0 * * *", every: day, durationMs: 48_000, failRate: 0.1, exitCode: 2},
		{kind: "command", name: "billing:send-statements", expression: "0 8 * * 1", every: 7 * day, offset: 8 * time.Hour, durationMs: 41_000},
		{kind: "exec", name: "mysqldump", description: "Nightly database backup", expression: "0 1 * * *", every: day, offset: time.Hour, durationMs: 96_000},
	},
	{ // Marketing Site
		{kind: "command", name: "sitemap:generate", expression: "0 3 * * *", every: day, offset: 3 * time.Hour, durationMs: 7600},
		{kind: "call", name: `App\Actions\SyncNewsletter@handle`, expression: "15 * * * *", every: time.Hour, offset: 15 * time.Minute, durationMs: 900, failRate: 0.02,
			errType: "RuntimeException", errMsg: "The newsletter provider answered with an empty list"},
	},
}

// down reports whether a project's scheduler wasn't running.
func down(project int, at, now time.Time) bool {
	ago := now.Sub(at)
	switch project {
	case 1:
		night := now.Truncate(day).Add(-3 * day)
		return !at.Before(night) && at.Before(night.Add(5*time.Hour))
	case 2:
		return ago < 26*time.Hour
	}
	return false
}

// after returns when the task is due next after t.
func (s scheduleSpec) after(t time.Time) time.Time {
	return t.Add(-s.offset).Truncate(s.every).Add(s.every + s.offset)
}

func (s scheduleSpec) task(at time.Time) ingest.ScheduledTask {
	sum := sha256.Sum256([]byte(s.kind + "\x00" + s.name + "\x00" + s.description + "\x00" + s.expression))
	return ingest.ScheduledTask{Key: hex.EncodeToString(sum[:16]), Kind: s.kind, Name: s.name, Description: s.description,
		Expression: s.expression, Timezone: "UTC", NextDueAt: s.after(at).Format(time.RFC3339Nano)}
}

func (s scheduleSpec) run(rng *rand.Rand, due, now time.Time) (ingest.ScheduledRun, bool) {
	started := due.Add(time.Duration(300+rng.IntN(2500)) * time.Millisecond)
	ms := int64(s.durationMs * math.Exp(rng.NormFloat64()*0.35))
	r := ingest.ScheduledRun{ID: newUUID(), Task: s.task(started), Status: store.ScheduleSucceeded, DurationMs: &ms, StartedAt: started.Format(time.RFC3339Nano)}
	exit := 0
	switch f := rng.Float64(); {
	case f < s.failRate:
		r.Status, exit = store.ScheduleFailed, max(1, s.exitCode)
		if s.errType != "" {
			r.Error = &ingest.ItemError{Type: s.errType, Message: s.errMsg}
		}
	case f < s.failRate+s.overlapRate:
		r.Status, r.SkipReason, ms = store.ScheduleSkipped, "overlap", 0
	}
	if r.Status != store.ScheduleSkipped {
		r.ExitCode = &exit
	}
	return r, !started.Add(time.Duration(ms) * time.Millisecond).After(now)
}

// scheduleBatch holds what a project's scheduler ran from one time to another.
func scheduleBatch(rng *rand.Rand, project int, specs []scheduleSpec, from, to, now time.Time) *ingest.TelemetryBatch {
	b := &ingest.TelemetryBatch{BatchID: newUUID(), Environment: "production"}
	for _, s := range specs {
		for due := s.after(from.Add(-time.Nanosecond)); due.Before(to); due = s.after(due) {
			if down(project, due, now) {
				continue
			}
			if r, done := s.run(rng, due, now); done {
				b.ScheduledRuns = append(b.ScheduledRuns, r)
			}
		}
	}
	return b
}

// seedSchedule stores every project's schedule and runs. long are more tasks
// for the first one; onlyLong leaves out the runs of the rest.
func seedSchedule(ctx context.Context, st *store.Store, rng *rand.Rand, days int, long []scheduleSpec, onlyLong bool) (runs int, err error) {
	now := time.Now().UTC()
	period := time.Duration(days) * day
	const step = 12 * time.Hour
	for pi, p := range projects {
		specs := scheduleFor[pi]
		if pi == 0 {
			specs = slices.Concat(specs, long)
		} else if onlyLong {
			break
		}
		ran := specs
		if onlyLong {
			ran = long
		}
		send := func(b *ingest.TelemetryBatch, asOf time.Time) error {
			if b.Len() == 0 {
				return nil
			}
			valid, err := ingest.ValidateTelemetry(b, p.envs, asOf)
			if err != nil {
				return fmt.Errorf("%s at %s: %w", p.name, asOf.Format(time.RFC3339), err)
			}
			_, _, err = st.IngestTelemetry(ctx, p.id, valid)
			runs += len(valid.ScheduledRuns)
			return err
		}
		for from := now.Add(-period).Truncate(step); from.Before(now); from = from.Add(step) {
			b := scheduleBatch(rng, pi, ran, from, from.Add(step), now)
			b.Release = releaseAt(from, now, period)
			if err := send(b, from.Add(step)); err != nil {
				return runs, err
			}
		}
		if down(pi, now, now) {
			continue
		}
		list := &ingest.TelemetryBatch{BatchID: newUUID(), Environment: "production"}
		for _, s := range specs { // the whole schedule: tasks left out count as removed
			list.ScheduledTasks = append(list.ScheduledTasks, s.task(now))
		}
		if err := send(list, now); err != nil {
			return runs, err
		}
	}
	return runs, nil
}
