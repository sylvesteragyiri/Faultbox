package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Telemetry is what the monitored apps do besides throwing: the Laravel
// notifications and mail they send, the artisan commands they run and how
// they use the cache (cache.go), every queue job they run (jobruns.go), the
// tasks on their schedule (schedule.go), the
// calls they make to other services (outgoing.go), the requests they answer
// (requests.go), how many jobs wait in their queues (queuesizes.go) and the
// state of their Octane workers (octane.go). It arrives in batches (POST /api/v1/telemetry); daily rollups keep the
// dashboard cheap, and failures (plus every command run) are kept one by one.

// NewAppNotification is one Laravel notification on one channel, as sent by
// a monitored app. Not to be confused with Faultbox's own alerts.
type NewAppNotification struct {
	UUID          string
	Environment   string
	Release       string
	Notification  string // class
	Channel       string
	Notifiable    string // class
	Failed        bool
	ErrorType     string
	ErrorMessage  string
	CorrelationID string
	OccurredAt    time.Time
}

// NewAppMail is one email sent directly: a Mailable or Mail::raw.
type NewAppMail struct {
	UUID          string
	Environment   string
	Release       string
	Mailable      string // class, or "raw"
	Mailer        string
	Recipients    int
	Failed        bool
	ErrorType     string
	ErrorMessage  string
	CorrelationID string
	OccurredAt    time.Time
}

// NewCommandRun is one artisan command run.
type NewCommandRun struct {
	UUID         string
	Environment  string
	Release      string
	Command      string
	ExitCode     int
	DurationMs   int64
	ErrorType    string
	ErrorMessage string
	StartedAt    time.Time
}

// TelemetryBatch is one validated batch.
type TelemetryBatch struct {
	BatchID       string
	Notifications []NewAppNotification
	Mails         []NewAppMail
	Commands      []NewCommandRun
	Cache         []NewCacheCount
	Jobs          []NewJobRun
	// ScheduledTasks is the app's schedule, sent now and then; ScheduledRuns
	// are runs and skips, each with its task.
	ScheduledTasks []NewScheduledTask
	ScheduledRuns  []NewScheduleRun
	Outgoing       []NewOutgoingCount
	// OutgoingSamples are slow and failed calls, already counted in Outgoing.
	OutgoingSamples []NewOutgoingSample
	// Requests are per route and hour, RequestMinutes the same requests per
	// minute for the whole app, and RequestSamples single ones, already
	// counted in both.
	Requests       []NewRequestCount
	RequestMinutes []NewRequestMinute
	RequestSamples []NewRequestSample
	// Queries are per shape and hour, QueryMinutes the same queries per
	// connection and minute, QuerySources what ran them, and QuerySamples
	// single ones, already counted.
	Queries      []NewQueryCount
	QueryMinutes []NewQueryMinute
	QuerySources []NewQuerySource
	QuerySamples []NewQuerySample
	QueueSizes   []NewQueueSize
	QueueWorkers []NewQueueWorker
	Octane       *NewOctaneReport // nil without Octane
}

// IngestTelemetry stores a batch in one transaction. A batch ID that was
// already stored is skipped and reported as a duplicate, so SDK retries
// never double-count. Each failed notification is also stored as an event
// of a notification issue; issues says what that did, for alerts.
func (s *Store) IngestTelemetry(ctx context.Context, projectID int64, b TelemetryBatch) (duplicate bool, issues []IngestResult, err error) {
	now := s.nowMs()
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO telemetry_batches (project_id, batch_id, received_at) VALUES (?, ?, ?)
			 ON CONFLICT (project_id, batch_id) DO NOTHING`, projectID, b.BatchID, now)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			duplicate = true
			return nil
		}
		var lastFailure int64
		for _, n := range b.Notifications {
			stored, err := ingestDelivery(ctx, tx, NotificationDeliveries, projectID, delivery{
				uuid: n.UUID, env: n.Environment, release: n.Release, name: n.Notification, channel: n.Channel,
				extra: n.Notifiable, failed: n.Failed, errType: n.ErrorType, errMsg: n.ErrorMessage,
				correlation: n.CorrelationID, at: n.OccurredAt,
			})
			if err != nil {
				return err
			}
			if !stored {
				continue
			}
			r, err := linkNotificationIssue(ctx, tx, projectID, n, now)
			if err != nil {
				return fmt.Errorf("notification %s: %w", n.UUID, err)
			}
			if !r.Duplicate {
				issues = append(issues, r)
				lastFailure = max(lastFailure, n.OccurredAt.UnixMilli())
			}
		}
		if lastFailure > 0 {
			if _, err := tx.ExecContext(ctx,
				`UPDATE projects SET last_event_at = MAX(COALESCE(last_event_at, 0), ?) WHERE id = ?`,
				lastFailure, projectID); err != nil {
				return err
			}
		}
		for _, m := range b.Mails {
			if _, err := ingestDelivery(ctx, tx, MailDeliveries, projectID, delivery{
				uuid: m.UUID, env: m.Environment, release: m.Release, name: m.Mailable, channel: m.Mailer,
				extra: m.Recipients, failed: m.Failed, errType: m.ErrorType, errMsg: m.ErrorMessage,
				correlation: m.CorrelationID, at: m.OccurredAt,
			}); err != nil {
				return err
			}
		}
		for _, c := range b.Commands {
			if err := ingestCommand(ctx, tx, projectID, c); err != nil {
				return err
			}
		}
		for _, c := range b.Cache {
			if err := ingestCache(ctx, tx, projectID, c); err != nil {
				return err
			}
		}
		if err := ingestJobRuns(ctx, tx, projectID, b.Jobs); err != nil {
			return err
		}
		if err := ingestSchedule(ctx, tx, projectID, now, b.ScheduledTasks, b.ScheduledRuns); err != nil {
			return err
		}
		if err := ingestOutgoing(ctx, tx, projectID, b.Outgoing, b.OutgoingSamples); err != nil {
			return err
		}
		if err := ingestRequests(ctx, tx, projectID, b); err != nil {
			return err
		}
		if err := ingestQueries(ctx, tx, projectID, b); err != nil {
			return err
		}
		if err := ingestQueueSizes(ctx, tx, projectID, now, b.QueueSizes); err != nil {
			return err
		}
		if err := ingestQueueWorkers(ctx, tx, projectID, now, b.QueueWorkers); err != nil {
			return err
		}
		return ingestOctane(ctx, tx, projectID, now, b.Octane)
	})
	if err != nil || duplicate {
		return duplicate, nil, err
	}
	return false, issues, nil
}

// ---- notification issues ----

// NotificationFingerprint groups failed notifications into issues: one per
// notification class, channel and error type, the way an exception groups
// by type and culprit. The message is left out because it often carries
// addresses or IDs.
func NotificationFingerprint(notification, channel, errType string) string {
	sum := sha256.Sum256([]byte("notification\x00" + notification + "\x00" + channel + "\x00" + errType))
	return hex.EncodeToString(sum[:])
}

// notificationContext is what the issue page shows about a failed
// notification, where an exception would show its request.
type notificationContext struct {
	Notification string `json:"notification"`
	Channel      string `json:"channel"`
	Notifiable   string `json:"notifiable"`
}

// notificationEvent turns a failed notification into an issue event. The
// notification class goes in job_name, which the issue page uses as its
// heading and search indexes.
func notificationEvent(projectID int64, n NewAppNotification) (NewEvent, error) {
	details, err := json.Marshal(notificationContext{Notification: n.Notification, Channel: n.Channel, Notifiable: n.Notifiable})
	if err != nil {
		return NewEvent{}, err
	}
	sample, err := json.Marshal(map[string]json.RawMessage{"notification": details})
	if err != nil {
		return NewEvent{}, err
	}
	return NewEvent{
		ProjectID:     projectID,
		UUID:          n.UUID,
		Category:      CategoryNotification,
		Level:         "error",
		Environment:   n.Environment,
		Release:       n.Release,
		Fingerprint:   NotificationFingerprint(n.Notification, n.Channel, n.ErrorType),
		ExceptionType: n.ErrorType,
		Message:       n.ErrorMessage,
		Culprit:       "via " + n.Channel + " to " + n.Notifiable,
		Stacktrace:    `{"frames":[]}`,
		CorrelationID: n.CorrelationID,
		EventContext:  string(details),
		SampleContext: string(sample),
		OccurredAt:    n.OccurredAt,
		Notification:  n.Notification,
	}, nil
}

// linkNotificationIssue stores a failed notification as an issue event and
// records the issue on the failure row.
func linkNotificationIssue(ctx context.Context, tx *sql.Tx, projectID int64, n NewAppNotification, now int64) (IngestResult, error) {
	ev, err := notificationEvent(projectID, n)
	if err != nil {
		return IngestResult{}, err
	}
	r, err := ingestOne(ctx, tx, &ev, now)
	if err != nil {
		return r, err
	}
	if r.Duplicate { // an event with this ID was already stored
		if err := tx.QueryRowContext(ctx, `SELECT issue_id FROM events WHERE project_id = ? AND event_uuid = ?`,
			projectID, n.UUID).Scan(&r.IssueID); err != nil {
			return r, err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE app_notification_failures SET issue_id = ? WHERE project_id = ? AND uuid = ?`,
		r.IssueID, projectID, n.UUID)
	return r, err
}

// unlinkedFailure is a failed notification stored without an issue.
type unlinkedFailure struct {
	projectID int64
	n         NewAppNotification
}

// backfillNotificationIssues links failures stored before notification
// issues existed (migration 00010). It runs when the store opens and only
// reads failures without an issue, so after the first run it finds none.
func (s *Store) backfillNotificationIssues(ctx context.Context) error {
	const batch = 500
	for {
		todo, err := s.unlinkedNotificationFailures(ctx, batch)
		if err != nil || len(todo) == 0 {
			return err
		}
		now := s.nowMs()
		if err := s.inTx(ctx, func(tx *sql.Tx) error {
			for _, u := range todo {
				if _, err := linkNotificationIssue(ctx, tx, u.projectID, u.n, now); err != nil {
					return fmt.Errorf("notification %s: %w", u.n.UUID, err)
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("link notification failures to issues: %w", err)
		}
		if len(todo) < batch {
			return nil
		}
	}
}

func (s *Store) unlinkedNotificationFailures(ctx context.Context, limit int) ([]unlinkedFailure, error) {
	rows, err := s.writer.QueryContext(ctx,
		`SELECT project_id, uuid, environment, COALESCE(release, ''), notification, channel, notifiable,
		        error_type, error_message, COALESCE(correlation_id, ''), occurred_at
		   FROM app_notification_failures WHERE issue_id IS NULL ORDER BY occurred_at, id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []unlinkedFailure
	for rows.Next() {
		var (
			u  unlinkedFailure
			at int64
		)
		if err := rows.Scan(&u.projectID, &u.n.UUID, &u.n.Environment, &u.n.Release, &u.n.Notification, &u.n.Channel,
			&u.n.Notifiable, &u.n.ErrorType, &u.n.ErrorMessage, &u.n.CorrelationID, &at); err != nil {
			return nil, err
		}
		u.n.OccurredAt, u.n.Failed = fromMs(at), true
		out = append(out, u)
	}
	return out, rows.Err()
}

// ---- notifications and mail: deliveries ----

// DeliveryKind describes a delivered signal's tables: sent and failed
// counts per name and channel, plus one row per failure.
type DeliveryKind struct {
	counts   string // daily rollup table
	failures string // failures table
	name     string // notification / mailable
	channel  string // channel / mailer
	extra    string // notifiable / recipients
	issues   bool   // failures are linked to issues (notifications only)
}

// The two delivered signals.
var (
	NotificationDeliveries = DeliveryKind{"app_notification_daily_counts", "app_notification_failures", "notification", "channel", "notifiable", true}
	MailDeliveries         = DeliveryKind{"app_mail_daily_counts", "app_mail_failures", "mailable", "mailer", "recipients", false}
)

type delivery struct {
	uuid, env, release, name, channel string
	extra                             any
	failed                            bool
	errType, errMsg, correlation      string
	at                                time.Time
}

// ingestDelivery counts a delivery and stores it if it failed. stored
// reports whether a new failure row was written.
func ingestDelivery(ctx context.Context, tx *sql.Tx, k DeliveryKind, projectID int64, d delivery) (stored bool, err error) {
	at := d.at.UnixMilli()
	sent, failed := 1, 0
	if d.failed {
		sent, failed = 0, 1
	}
	// Table and column names come from the two constant kinds above.
	cols := k.name + ", " + k.channel
	countQuery := "INSERT INTO " + k.counts + " (day, project_id, environment, " + cols + ", sent, failed, last_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (day, project_id, environment, " + cols + ") DO UPDATE SET sent = sent + excluded.sent, failed = failed + excluded.failed, last_at = MAX(last_at, excluded.last_at)" //nolint:gosec // G202: constant identifiers
	if _, err := tx.ExecContext(ctx, countQuery, at/dayMs, projectID, d.env, d.name, d.channel, sent, failed, at); err != nil {
		return false, err
	}
	if !d.failed {
		return false, nil
	}
	failureQuery := "INSERT INTO " + k.failures + " (project_id, uuid, environment, release, " + cols + ", " + k.extra + ", error_type, error_message, correlation_id, occurred_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (project_id, uuid) DO NOTHING" //nolint:gosec // G202: constant identifiers
	res, err := tx.ExecContext(ctx, failureQuery,
		projectID, d.uuid, d.env, nullString(d.release), d.name, d.channel, d.extra,
		d.errType, d.errMsg, nullString(d.correlation), at)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// TelemetryScope selects telemetry by project and environment. Zero values
// mean "all".
type TelemetryScope struct {
	ProjectID   int64
	Environment string
}

func (sc TelemetryScope) where(column string, first int64) (string, []any) {
	return sc.whereOn("", column, first)
}

// whereOn is where for a query that names its table: alias is prefixed
// to every column, such as "f.".
func (sc TelemetryScope) whereOn(alias, column string, first int64) (string, []any) {
	clause := ` WHERE ` + alias + column + ` >= ?`
	args := []any{first}
	if sc.ProjectID > 0 {
		clause += ` AND ` + alias + `project_id = ?`
		args = append(args, sc.ProjectID)
	}
	if sc.Environment != "" {
		clause += ` AND ` + alias + `environment = ?`
		args = append(args, sc.Environment)
	}
	return clause, args
}

// StatsSort orders the per-name telemetry tables.
type StatsSort string

// The orders the Jobs, Commands, Notifications and Mail tables offer. Not
// every table has every order; an unknown one falls back to SortFailing.
const (
	SortFailing StatsSort = "failing" // the most failures first
	SortBusiest StatsSort = "busiest"
	SortSlowest StatsSort = "slowest" // the longest average run
	SortRate    StatsSort = "rate"    // the highest share of failures
	SortNext    StatsSort = "next"    // due soonest (scheduled tasks)
)

// StatsQuery narrows and orders a per-name telemetry table.
type StatsQuery struct {
	Search string // matches part of any name column, ignoring case
	Sort   StatsSort
	Asc    bool // the lowest first; only in tables ordered by any column
	Limit  int
	Offset int // rows to skip, for a later page; not used by OctaneWorkers
}

// order is an ORDER BY of one of the expressions, or of the fallback's.
func (q StatsQuery) order(by map[StatsSort]string, fallback StatsSort) string {
	expr, ok := by[q.Sort]
	if !ok {
		expr = by[fallback]
	}
	if q.Asc {
		return expr + " ASC"
	}
	return expr + " DESC"
}

// p95SQL is percentileOf's 95th percentile as an aggregate over the bucket
// columns (d0, d1 and so on for "d"), to order by. total and maxSeen are
// aggregates.
func p95SQL(column string, bounds []int64, total, maxSeen string) string {
	seen, whens := "", ""
	for i, bound := range bounds {
		if i > 0 {
			seen += " + "
		}
		seen += "SUM(" + column + strconv.Itoa(i) + ")"
		whens += " WHEN " + seen + " >= (" + total + " * 95 + 99) / 100 THEN MIN(" + strconv.FormatInt(bound, 10) + ", " + maxSeen + ")"
	}
	return "CASE" + whens + " ELSE " + maxSeen + " END"
}

// search returns a clause matching q.Search in any of the columns.
func (q StatsQuery) search(args []any, columns ...string) (string, []any) {
	if q.Search == "" {
		return "", args
	}
	pattern := "%" + escapeLike(q.Search) + "%"
	ors := make([]string, len(columns))
	for i, c := range columns {
		ors[i] = c + ` LIKE ? ESCAPE '\'`
		args = append(args, pattern)
	}
	return ` AND (` + strings.Join(ors, " OR ") + `)`, args
}

func (s *Store) firstDay(days int) int64 { return s.now().UTC().UnixMilli()/dayMs - int64(days) + 1 }

// DeliverySummary counts deliveries over a window.
type DeliverySummary struct {
	Sent   int64
	Failed int64
}

// FailurePercent is Failed as a percentage of all attempts, to one decimal.
func (d DeliverySummary) FailurePercent() float64 { return percent1(d.Failed, d.Sent+d.Failed) }

// Attempts counts what was sent and what failed.
func (d DeliverySummary) Attempts() int64 { return d.Sent + d.Failed }

func percent1(part, total int64) float64 {
	if total == 0 {
		return 0
	}
	return float64(int64(float64(part)/float64(total)*1000+0.5)) / 10
}

// DeliverySummary totals the last `days` days.
func (s *Store) DeliverySummary(ctx context.Context, k DeliveryKind, sc TelemetryScope, days int) (DeliverySummary, error) {
	var out DeliverySummary
	where, args := sc.where("day", s.firstDay(days))
	query := `SELECT COALESCE(SUM(sent), 0), COALESCE(SUM(failed), 0) FROM ` + k.counts + where //nolint:gosec // G202: constant identifiers
	err := s.reader.QueryRowContext(ctx, query, args...).Scan(&out.Sent, &out.Failed)
	return out, err
}

// DeliveryTrend returns sent (Errors) and failed (QueueFailures) per day,
// oldest first.
func (s *Store) DeliveryTrend(ctx context.Context, k DeliveryKind, sc TelemetryScope, days int) ([]DayCount, error) {
	first := s.firstDay(days)
	where, args := sc.where("day", first)
	query := `SELECT day, SUM(sent), SUM(failed) FROM ` + k.counts + where + ` GROUP BY day` //nolint:gosec // G202: constant identifiers
	return s.dayCounts(ctx, query, args, first, days)
}

func (s *Store) dayCounts(ctx context.Context, query string, args []any, first int64, days int) ([]DayCount, error) {
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]DayCount, days)
	for i := range out {
		out[i].Day = time.UnixMilli((first + int64(i)) * dayMs).UTC()
	}
	for rows.Next() {
		var day, a, b int64
		if err := rows.Scan(&day, &a, &b); err != nil {
			return nil, err
		}
		if i := day - first; i >= 0 && i < int64(days) {
			out[i].Errors, out[i].QueueFailures = a, b
		}
	}
	return out, rows.Err()
}

// DeliveryStat is one notification class or mailable on one channel or mailer.
type DeliveryStat struct {
	Name    string
	Channel string
	Sent    int64
	Failed  int64
	LastAt  time.Time
}

// FailurePercent is Failed as a percentage of all attempts, to one decimal.
func (d DeliveryStat) FailurePercent() float64 { return percent1(d.Failed, d.Sent+d.Failed) }

// DeliveryChannel is one channel or mailer over a window.
type DeliveryChannel struct {
	Name   string
	Sent   int64
	Failed int64
}

// DeliveryChannels lists the busiest channels or mailers over the last `days`
// days, and counts them all.
func (s *Store) DeliveryChannels(ctx context.Context, k DeliveryKind, sc TelemetryScope, days, limit int) ([]DeliveryChannel, int, error) {
	where, args := sc.where("day", s.firstDay(days))
	query := `SELECT COUNT(*) OVER (), ` + k.channel + `, SUM(sent), SUM(failed) FROM ` + k.counts + where + //nolint:gosec // G202: constant identifiers
		` GROUP BY 2 ORDER BY SUM(sent + failed) DESC, 2 LIMIT ?`
	rows, err := s.reader.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var (
		out   []DeliveryChannel
		total int
	)
	for rows.Next() {
		var c DeliveryChannel
		if err := rows.Scan(&total, &c.Name, &c.Sent, &c.Failed); err != nil {
			return nil, 0, err
		}
		out = append(out, c)
	}
	return out, total, rows.Err()
}

// The columns of the notifications and mail tables that no other table has.
const (
	SortName    StatsSort = "name"
	SortChannel StatsSort = "channel"
)

// orders maps the columns to what they sort by.
func (k DeliveryKind) orders() map[StatsSort]string {
	return map[StatsSort]string{
		SortName:    `LOWER(` + k.name + `)`,
		SortChannel: `LOWER(` + k.channel + `)`,
		SortBusiest: `SUM(sent)`,
		SortFailing: `SUM(failed)`,
		SortRate:    `SUM(failed) * 1.0 / MAX(SUM(sent + failed), 1)`,
		SortLastRun: `MAX(last_at)`,
	}
}

// DeliveryStats lists names per channel over the last `days` days, by
// default the ones failing most first, and counts all that match.
func (s *Store) DeliveryStats(ctx context.Context, k DeliveryKind, sc TelemetryScope, days int, q StatsQuery) ([]DeliveryStat, int, error) {
	where, args := sc.where("day", s.firstDay(days))
	match, args := q.search(args, k.name, k.channel)
	args = append(args, q.Limit, q.Offset)
	query := `SELECT COUNT(*) OVER (), ` + k.name + `, ` + k.channel + `, SUM(sent), SUM(failed), MAX(last_at) FROM ` + k.counts + where + match + //nolint:gosec // G202: constant identifiers
		` GROUP BY 2, 3 ORDER BY ` + q.order(k.orders(), SortFailing) + `, SUM(sent + failed) DESC, 2, 3 LIMIT ? OFFSET ?`
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var (
		out   []DeliveryStat
		total int
	)
	for rows.Next() {
		var (
			d  DeliveryStat
			at int64
		)
		if err := rows.Scan(&total, &d.Name, &d.Channel, &d.Sent, &d.Failed, &at); err != nil {
			return nil, 0, err
		}
		d.LastAt = fromMs(at)
		out = append(out, d)
	}
	return out, total, rows.Err()
}

// DeliveryFailure is one failed notification or mail.
type DeliveryFailure struct {
	UUID          string
	ProjectID     int64
	Environment   string
	Release       string
	Name          string
	Channel       string
	Extra         string // the notifiable's class, or the number of recipients
	ErrorType     string
	ErrorMessage  string
	CorrelationID string
	OccurredAt    time.Time
	// IssueID and IssueStatus: the issue a failed notification belongs to;
	// 0 and "" for mail, and for a failure not linked yet.
	IssueID     int64
	IssueStatus string
}

// DeliveryFailures lists the latest failures, newest first.
func (s *Store) DeliveryFailures(ctx context.Context, k DeliveryKind, sc TelemetryScope, limit int) ([]DeliveryFailure, error) {
	where, args := sc.whereOn("f.", "occurred_at", 0)
	args = append(args, limit)
	issue, join := `0, ''`, ``
	if k.issues {
		issue, join = `COALESCE(f.issue_id, 0), COALESCE(i.status, '')`, ` LEFT JOIN issues i ON i.id = f.issue_id`
	}
	query := `SELECT f.uuid, f.project_id, f.environment, COALESCE(f.release, ''), f.` + k.name + `, f.` + k.channel + `, CAST(f.` + k.extra + ` AS TEXT), ` + //nolint:gosec // G202: constant identifiers
		`f.error_type, f.error_message, COALESCE(f.correlation_id, ''), f.occurred_at, ` + issue + ` FROM ` + k.failures + ` f` + join + where +
		` ORDER BY f.occurred_at DESC, f.id DESC LIMIT ?`
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DeliveryFailure
	for rows.Next() {
		var (
			f  DeliveryFailure
			at int64
		)
		if err := rows.Scan(&f.UUID, &f.ProjectID, &f.Environment, &f.Release, &f.Name, &f.Channel, &f.Extra,
			&f.ErrorType, &f.ErrorMessage, &f.CorrelationID, &at, &f.IssueID, &f.IssueStatus); err != nil {
			return nil, err
		}
		f.OccurredAt = fromMs(at)
		out = append(out, f)
	}
	return out, rows.Err()
}

// FailureScanLimit bounds how many recent failures the reason lists group,
// so a burst of failures can't slow the page down.
const FailureScanLimit = 5000

// DeliveryFailureGroup is one reason a notification or mailable failed,
// with its latest failure.
type DeliveryFailureGroup struct {
	DeliveryFailure
	Count int64
}

// DeliveryFailureGroups groups the last `days` days of failures, up to the
// latest FailureScanLimit, by name, channel and error: most frequent first.
func (s *Store) DeliveryFailureGroups(ctx context.Context, k DeliveryKind, sc TelemetryScope, days, limit int) ([]DeliveryFailureGroup, error) {
	where, args := sc.where("occurred_at", s.firstDay(days)*dayMs)
	args = append(args, FailureScanLimit, limit)
	issueID, issue, join := `0 AS issue_id`, `0, ''`, ``
	if k.issues {
		issueID, issue, join = `issue_id`, `COALESCE(g.issue_id, 0), COALESCE(i.status, '')`, ` LEFT JOIN issues i ON i.id = g.issue_id`
	}
	// With a single MAX, SQLite takes the other columns from the row holding
	// the maximum: the group's latest failure.
	query := `SELECT g.uuid, g.project_id, g.environment, COALESCE(g.release, ''), g.name, g.channel, CAST(g.extra AS TEXT), ` + //nolint:gosec // G202: constant identifiers
		`g.error_type, g.error_message, COALESCE(g.correlation_id, ''), g.latest, g.failures, ` + issue + ` FROM (
		  SELECT uuid, project_id, environment, release, name, channel, extra, error_type, error_message, correlation_id, issue_id,
		         MAX(occurred_at) AS latest, COUNT(*) AS failures
		    FROM (SELECT uuid, project_id, environment, release, ` + k.name + ` AS name, ` + k.channel + ` AS channel, ` + k.extra + ` AS extra,
		                 error_type, error_message, correlation_id, occurred_at, ` + issueID + `
		            FROM ` + k.failures + where + ` ORDER BY occurred_at DESC LIMIT ?)
		   GROUP BY name, channel, error_type, error_message
		   ORDER BY failures DESC, latest DESC LIMIT ?) g` + join + ` ORDER BY g.failures DESC, g.latest DESC`
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DeliveryFailureGroup
	for rows.Next() {
		var (
			g  DeliveryFailureGroup
			at int64
		)
		if err := rows.Scan(&g.UUID, &g.ProjectID, &g.Environment, &g.Release, &g.Name, &g.Channel, &g.Extra,
			&g.ErrorType, &g.ErrorMessage, &g.CorrelationID, &at, &g.Count, &g.IssueID, &g.IssueStatus); err != nil {
			return nil, err
		}
		g.OccurredAt = fromMs(at)
		out = append(out, g)
	}
	return out, rows.Err()
}

// ---- commands ----

func ingestCommand(ctx context.Context, tx *sql.Tx, projectID int64, c NewCommandRun) error {
	at := c.StartedAt.UnixMilli()
	failed := 0
	if c.ExitCode != 0 {
		failed = 1
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO app_command_runs (project_id, uuid, environment, release, command, exit_code, duration_ms, failed,
		                               error_type, error_message, started_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (project_id, uuid) DO NOTHING`,
		projectID, c.UUID, c.Environment, nullString(c.Release), c.Command, c.ExitCode, c.DurationMs, failed,
		nullString(c.ErrorType), nullString(c.ErrorMessage), at)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil // a run already stored in another batch
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO app_command_daily_counts (day, project_id, environment, command, runs, failed, total_ms, max_ms, last_at, last_exit)
		 VALUES (?, ?, ?, ?, 1, ?, ?, ?, ?, ?)
		 ON CONFLICT (day, project_id, environment, command) DO UPDATE SET
		   runs = runs + 1, failed = failed + excluded.failed, total_ms = total_ms + excluded.total_ms,
		   max_ms = MAX(max_ms, excluded.max_ms),
		   last_exit = CASE WHEN excluded.last_at >= last_at THEN excluded.last_exit ELSE last_exit END,
		   last_at = MAX(last_at, excluded.last_at)`,
		at/dayMs, projectID, c.Environment, c.Command, failed, c.DurationMs, c.DurationMs, at, c.ExitCode)
	return err
}

// CommandSummary counts command runs over a window.
type CommandSummary struct {
	Runs     int64
	Failed   int64
	Commands int64 // distinct commands
	TotalMs  int64
	MaxMs    int64
}

// FailurePercent is Failed as a percentage of Runs, to one decimal.
func (c CommandSummary) FailurePercent() float64 { return percent1(c.Failed, c.Runs) }

// AvgMs is the mean run time in milliseconds.
func (c CommandSummary) AvgMs() int64 {
	if c.Runs == 0 {
		return 0
	}
	return c.TotalMs / c.Runs
}

// CommandSummary totals the last `days` days.
func (s *Store) CommandSummary(ctx context.Context, sc TelemetryScope, days int) (CommandSummary, error) {
	var out CommandSummary
	where, args := sc.where("day", s.firstDay(days))
	query := `SELECT COALESCE(SUM(runs), 0), COALESCE(SUM(failed), 0), COUNT(DISTINCT command), COALESCE(SUM(total_ms), 0), COALESCE(MAX(max_ms), 0) FROM app_command_daily_counts` + where //nolint:gosec // G202: where is built from constants
	err := s.reader.QueryRowContext(ctx, query, args...).Scan(&out.Runs, &out.Failed, &out.Commands, &out.TotalMs, &out.MaxMs)
	return out, err
}

// CommandDay is one day's command runs.
type CommandDay struct {
	Day     time.Time
	Runs    int64
	Failed  int64
	TotalMs int64
	MaxMs   int64
}

// AvgMs is the mean run time in milliseconds.
func (c CommandDay) AvgMs() int64 { return c.TotalMs / max(c.Runs, 1) }

// CommandTrend returns the last `days` days, oldest first.
func (s *Store) CommandTrend(ctx context.Context, sc TelemetryScope, days int) ([]CommandDay, error) {
	first := s.firstDay(days)
	where, args := sc.where("day", first)
	query := `SELECT day, SUM(runs), SUM(failed), SUM(total_ms), MAX(max_ms) FROM app_command_daily_counts` + where + ` GROUP BY day` //nolint:gosec // G202: where is built from constants
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]CommandDay, days)
	for i := range out {
		out[i].Day = time.UnixMilli((first + int64(i)) * dayMs).UTC()
	}
	for rows.Next() {
		var (
			day int64
			c   CommandDay
		)
		if err := rows.Scan(&day, &c.Runs, &c.Failed, &c.TotalMs, &c.MaxMs); err != nil {
			return nil, err
		}
		if i := day - first; i >= 0 && i < int64(days) {
			c.Day = out[i].Day
			out[i] = c
		}
	}
	return out, rows.Err()
}

// CommandStat is one command over a window.
type CommandStat struct {
	Command  string
	Runs     int64
	Failed   int64
	TotalMs  int64
	MaxMs    int64
	LastAt   time.Time
	LastExit int
}

// AvgMs is the mean run time in milliseconds.
func (c CommandStat) AvgMs() int64 {
	if c.Runs == 0 {
		return 0
	}
	return c.TotalMs / c.Runs
}

// FailurePercent is Failed as a percentage of Runs, to one decimal.
func (c CommandStat) FailurePercent() float64 { return percent1(c.Failed, c.Runs) }

// The columns of the commands table that no other table has.
const (
	SortCommand StatsSort = "command"
	SortMax     StatsSort = "max" // the longest single run
	SortLastRun StatsSort = "last_run"
)

var commandOrders = map[StatsSort]string{
	SortCommand: `LOWER(command)`,
	SortBusiest: `SUM(runs)`,
	SortFailing: `SUM(failed)`,
	SortTotal:   `SUM(total_ms)`,
	SortSlowest: `SUM(total_ms) / MAX(SUM(runs), 1)`,
	SortMax:     `MAX(max_ms)`,
	SortLastRun: `MAX(last_at)`,
}

// CommandStats lists commands over the last `days` days, by default the
// ones failing most first, and how many matched in all.
func (s *Store) CommandStats(ctx context.Context, sc TelemetryScope, days int, q StatsQuery) ([]CommandStat, int, error) {
	where, args := sc.where("day", s.firstDay(days))
	match, args := q.search(args, "command")
	args = append(args, q.Limit, q.Offset)
	// The last exit code is the latest day's. It is packed below that day's
	// time, so one MAX finds both. Exit codes go from -1 to 255.
	const statsSelect = `SELECT COUNT(*) OVER (), command, SUM(runs), SUM(failed), SUM(total_ms), MAX(max_ms), MAX(last_at * 512 + last_exit + 1)
	  FROM app_command_daily_counts`
	query := statsSelect + where + match + //nolint:gosec // G202: built from constants
		` GROUP BY command ORDER BY ` + q.order(commandOrders, SortFailing) + `, SUM(runs) DESC, command LIMIT ? OFFSET ?`
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var (
		out   []CommandStat
		total int
	)
	for rows.Next() {
		var (
			c    CommandStat
			last int64
		)
		if err := rows.Scan(&total, &c.Command, &c.Runs, &c.Failed, &c.TotalMs, &c.MaxMs, &last); err != nil {
			return nil, 0, err
		}
		c.LastAt, c.LastExit = fromMs(last/512), int(last%512)-1
		out = append(out, c)
	}
	return out, total, rows.Err()
}

// CommandRun is one stored run.
type CommandRun struct {
	ProjectID    int64
	Environment  string
	Release      string
	Command      string
	ExitCode     int
	DurationMs   int64
	Failed       bool
	ErrorType    string
	ErrorMessage string
	StartedAt    time.Time
}

// RecentCommandRuns lists the latest runs, newest first; only failed ones
// when failedOnly is set.
func (s *Store) RecentCommandRuns(ctx context.Context, sc TelemetryScope, failedOnly bool, limit int) ([]CommandRun, error) {
	where, args := sc.where("started_at", 0)
	if failedOnly {
		where += ` AND failed = 1`
	}
	args = append(args, limit)
	const runsSelect = `SELECT project_id, environment, COALESCE(release, ''), command, exit_code, duration_ms, failed,
	       COALESCE(error_type, ''), COALESCE(error_message, ''), started_at FROM app_command_runs`
	query := runsSelect + where + ` ORDER BY started_at DESC, id DESC LIMIT ?` //nolint:gosec // G202: where is built from constants
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CommandRun
	for rows.Next() {
		var (
			c  CommandRun
			at int64
		)
		if err := rows.Scan(&c.ProjectID, &c.Environment, &c.Release, &c.Command, &c.ExitCode, &c.DurationMs, &c.Failed,
			&c.ErrorType, &c.ErrorMessage, &at); err != nil {
			return nil, err
		}
		c.StartedAt = fromMs(at)
		out = append(out, c)
	}
	return out, rows.Err()
}

// CommandFailureGroup is one reason a command failed, with its latest run.
type CommandFailureGroup struct {
	CommandRun
	Count int64
}

// CommandFailureGroups groups the last `days` days of failed runs, up to the
// latest FailureScanLimit, by command, exit code and error: most frequent
// first.
func (s *Store) CommandFailureGroups(ctx context.Context, sc TelemetryScope, days, limit int) ([]CommandFailureGroup, error) {
	where, args := sc.where("started_at", s.firstDay(days)*dayMs)
	args = append(args, FailureScanLimit, limit)
	// With a single MAX, SQLite takes the other columns from the latest run.
	query := `SELECT project_id, environment, COALESCE(release, ''), command, exit_code, duration_ms, ` + //nolint:gosec // G202: where is built from constants
		`COALESCE(error_type, ''), COALESCE(error_message, ''), MAX(started_at) AS latest, COUNT(*) AS failures
	            FROM (SELECT * FROM app_command_runs` + where + ` AND failed = 1 ORDER BY started_at DESC LIMIT ?)
	           GROUP BY command, exit_code, error_type, error_message
	           ORDER BY failures DESC, latest DESC LIMIT ?`
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CommandFailureGroup
	for rows.Next() {
		g := CommandFailureGroup{CommandRun: CommandRun{Failed: true}}
		var at int64
		if err := rows.Scan(&g.ProjectID, &g.Environment, &g.Release, &g.Command, &g.ExitCode, &g.DurationMs,
			&g.ErrorType, &g.ErrorMessage, &at, &g.Count); err != nil {
			return nil, err
		}
		g.StartedAt = fromMs(at)
		out = append(out, g)
	}
	return out, rows.Err()
}

// KnownEnvironments lists the environments seen for a project (or every
// project when projectID is 0): in issues, telemetry, and the project's
// configured list. Used by the scope switcher.
func (s *Store) KnownEnvironments(ctx context.Context, projectID int64) ([]string, error) {
	query := `SELECT environment FROM (
	            SELECT e.environment FROM issue_environments e JOIN issues i ON i.id = e.issue_id WHERE ?1 = 0 OR i.project_id = ?1
	            UNION SELECT environment FROM app_notification_daily_counts WHERE ?1 = 0 OR project_id = ?1
	            UNION SELECT environment FROM app_mail_daily_counts WHERE ?1 = 0 OR project_id = ?1
	            UNION SELECT environment FROM app_command_daily_counts WHERE ?1 = 0 OR project_id = ?1
	            UNION SELECT environment FROM app_cache_daily_counts WHERE ?1 = 0 OR project_id = ?1
	            UNION SELECT environment FROM queue_job_daily_counts WHERE ?1 = 0 OR project_id = ?1
	            UNION SELECT environment FROM app_outgoing_daily_counts WHERE ?1 = 0 OR project_id = ?1
	            UNION SELECT environment FROM app_request_daily_totals WHERE ?1 = 0 OR project_id = ?1
	            UNION SELECT environment FROM app_query_daily_totals WHERE ?1 = 0 OR project_id = ?1
	            UNION SELECT name FROM project_environments WHERE ?1 = 0 OR project_id = ?1
	          ) ORDER BY 1 LIMIT 50`
	return s.strings(ctx, query, projectID)
}
