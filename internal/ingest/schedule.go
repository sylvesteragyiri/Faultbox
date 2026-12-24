package ingest

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Limits for scheduled tasks.
const (
	maxTaskNameLen     = 255
	maxTaskDescription = 200
	maxExpressionLen   = 255
	maxTimezoneLen     = 64
	// A task on February 29 can be 8 years away.
	maxNextDue = 9 * 366 * 24 * time.Hour
)

// ScheduledTask is one task on the app's schedule. Never a command's
// arguments: only its name, and the description the app gave it.
type ScheduledTask struct {
	// Key identifies the task on every server: a hash of what runs and when.
	Key           string `json:"key"`
	Kind          string `json:"kind"` // command, job, call or exec
	Name          string `json:"name"` // the command, class or program
	Description   string `json:"description"`
	Expression    string `json:"expression"`     // cron
	RepeatSeconds int    `json:"repeat_seconds"` // for tasks that run more than once a minute
	Timezone      string `json:"timezone"`
	NextDueAt     string `json:"next_due_at"` // empty when it never comes round
}

// ScheduledRun is one run of a task, or one time it was due and skipped.
type ScheduledRun struct {
	ID         string        `json:"id"`
	Task       ScheduledTask `json:"task"`
	Status     string        `json:"status"`      // succeeded, failed or skipped
	SkipReason string        `json:"skip_reason"` // overlap or condition
	ExitCode   *int          `json:"exit_code"`
	DurationMs *int64        `json:"duration_ms"`
	StartedAt  string        `json:"started_at"`
	Error      *ItemError    `json:"error"` // when it threw
}

var (
	taskKeyRe    = regexp.MustCompile(`^[0-9a-f]{32}$`)
	taskNameRe   = regexp.MustCompile(`^[A-Za-z0-9_.:@\\-]+$`)
	expressionRe = regexp.MustCompile(`^[A-Za-z0-9*/,#?LW @-]+$`)
	timezoneRe   = regexp.MustCompile(`^[A-Za-z0-9_+:/-]+$`)
	emailRe      = regexp.MustCompile(`[^\s@]+@[^\s@]+\.[^\s@]+`)
)

// scheduledTask validates a task; at is where it is in the batch.
func (v *telemetryValidator) scheduledTask(at string, it ScheduledTask, env string) store.NewScheduledTask {
	t := store.NewScheduledTask{Environment: env, Key: it.Key, Kind: it.Kind, Expression: strings.TrimSpace(it.Expression), RepeatSeconds: it.RepeatSeconds, Timezone: it.Timezone}
	if !taskKeyRe.MatchString(it.Key) {
		v.fail(at+".key", "must be 32 hexadecimal digits")
	}
	if !slices.Contains(store.ScheduleKinds, it.Kind) {
		v.fail(at+".kind", "must be one of %s", strings.Join(store.ScheduleKinds, ", "))
	}
	// No spaces, so a command line with its arguments can't be stored.
	if len(it.Name) > maxTaskNameLen || !taskNameRe.MatchString(it.Name) {
		v.fail(at+".name", "must be a command, class or program name without arguments (max %d characters)", maxTaskNameLen)
	}
	t.Name = strings.TrimPrefix(it.Name, `\`)
	if !utf8.ValidString(it.Description) || strings.IndexFunc(it.Description, unicode.IsControl) >= 0 {
		v.fail(at+".description", "must be printable text")
	}
	t.Description = truncate(emailRe.ReplaceAllString(strings.TrimSpace(it.Description), Redacted), maxTaskDescription)
	if len(t.Expression) > maxExpressionLen || !expressionRe.MatchString(t.Expression) {
		v.fail(at+".expression", "must be a cron expression (max %d characters)", maxExpressionLen)
	}
	if it.RepeatSeconds < 0 || it.RepeatSeconds > 59 {
		v.fail(at+".repeat_seconds", "must be from 0 to 59")
	}
	if len(it.Timezone) > maxTimezoneLen || !timezoneRe.MatchString(it.Timezone) {
		v.fail(at+".timezone", "must be a timezone name such as UTC or Africa/Accra")
	}
	if it.NextDueAt != "" {
		next, err := time.Parse(time.RFC3339Nano, it.NextDueAt)
		if err != nil || next.Before(v.now.Add(-MaxPastSkew)) || next.After(v.now.Add(maxNextDue)) {
			v.fail(at+".next_due_at", "must be the RFC 3339 time the task runs next")
		}
		t.NextDueAt = next.UTC()
	}
	return t
}

func (v *telemetryValidator) scheduledRun(at string, it ScheduledRun, env, release string) store.NewScheduleRun {
	r := store.NewScheduleRun{Task: v.scheduledTask(at+".task", it.Task, env), Release: release, Status: it.Status, ExitCode: it.ExitCode}
	r.UUID = v.id(at+".id", it.ID)
	if !slices.Contains(store.ScheduleStatuses, it.Status) {
		v.fail(at+".status", "must be one of %s", strings.Join(store.ScheduleStatuses, ", "))
	}
	if it.Status == store.ScheduleSkipped {
		if it.SkipReason != "" && it.SkipReason != "overlap" && it.SkipReason != "condition" {
			v.fail(at+".skip_reason", "must be overlap or condition")
		}
		r.SkipReason = it.SkipReason
	}
	if it.ExitCode != nil && (*it.ExitCode < -1 || *it.ExitCode > 255) {
		v.fail(at+".exit_code", "must be from -1 to 255")
	}
	switch {
	case it.DurationMs == nil:
		v.fail(at+".duration_ms", "is required")
	case *it.DurationMs < 0 || *it.DurationMs > maxCommandDuration.Milliseconds():
		v.fail(at+".duration_ms", "must be from 0 to %d", maxCommandDuration.Milliseconds())
	default:
		r.DurationMs = *it.DurationMs
	}
	r.StartedAt = v.timestamp(at+".started_at", it.StartedAt)
	if it.Error != nil {
		r.ErrorType = truncate(strings.TrimSpace(it.Error.Type), maxClassLen)
		r.ErrorMessage = truncate(strings.TrimSpace(it.Error.Message), maxNotificationError)
	}
	return r
}
