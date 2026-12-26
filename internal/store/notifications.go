package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Notification channel kinds.
const (
	ChannelEmail   = "email"
	ChannelWebhook = "webhook"
)

// Notification triggers (PRD §4.7).
const (
	TriggerNewIssue     = "new_issue"
	TriggerRegression   = "regression"
	TriggerQueueFailure = "queue_failure"
	TriggerThreshold    = "threshold"
	TriggerTest         = "test"
)

// Notification delivery statuses.
const (
	NotificationPending = "pending"
	NotificationSent    = "sent"
	NotificationFailed  = "failed"
)

// SMTP connection security modes.
const (
	SMTPStartTLS = "starttls" // plain connection upgraded with STARTTLS (port 587)
	SMTPTLS      = "tls"      // implicit TLS (port 465)
	SMTPNone     = "none"     // no encryption: only for a local relay
)

// Email providers: how an email channel hands its messages over.
const (
	ProviderSMTP   = "smtp"
	ProviderResend = "resend" // the Resend web API; the channel's secret is its API key
)

// ChannelConfig holds a channel's non-secret settings, stored as JSON.
type ChannelConfig struct {
	// Email. Provider is empty on channels saved before Resend was added:
	// read it with EmailProvider.
	Provider string   `json:"provider,omitempty"`
	Host     string   `json:"host,omitempty"`
	Port     int      `json:"port,omitempty"`
	Security string   `json:"security,omitempty"`
	Username string   `json:"username,omitempty"`
	From     string   `json:"from,omitempty"`
	To       []string `json:"to,omitempty"`
	// Webhook
	URL string `json:"url,omitempty"`
}

// EmailProvider returns the provider of an email channel.
func (c ChannelConfig) EmailProvider() string {
	if c.Provider == "" {
		return ProviderSMTP
	}
	return c.Provider
}

// Channel is a notification destination and the rules for when it fires.
type Channel struct {
	ID           int64
	Name         string
	Kind         string
	Enabled      bool
	Config       ChannelConfig
	Secret       []byte // sealed with auth.Seal; nil when none is stored
	ProjectID    int64  // 0: every project
	Environments []string
	// Triggers
	OnNewIssue      bool
	OnRegression    bool
	OnQueueFailure  bool
	ThresholdCount  int // 0 = off
	ThresholdWindow int // minutes
	// A host the app calls, over one OutgoingPeriod: alert when at least
	// this share of its calls fails, or when its p95 duration is longer than
	// this. 0 = off. Periods with fewer than OutgoingMinCalls calls are skipped.
	OutgoingFailurePercent int
	OutgoingP95Ms          int64 // one of OutgoingP95Limits
	OutgoingMinCalls       int
	// The app's Octane workers: a request past its threshold, every worker
	// busy, memory that keeps climbing, and at least this many crashes in an
	// hour (0 = off).
	OctaneStuck     bool
	OctaneSaturated bool
	OctaneLeak      bool
	OctaneCrashes   int
	// One of the app's queues: its oldest job has waited this many minutes,
	// or this many jobs are waiting. 0 = off.
	QueueWaitMinutes int
	QueueWaitingJobs int
	// A queue that had a worker has had none for this many minutes. 0 = off.
	QueueNoWorkerMinutes int
	// Cooldown is the minimum gap, in minutes, between alerts for the same
	// issue and trigger, or the same host, route or queue and rule, on this channel.
	Cooldown  int
	CreatedAt time.Time
	UpdatedAt time.Time
}

// WatchesOutgoing reports whether the channel alerts about hosts at all.
func (c Channel) WatchesOutgoing() bool { return c.OutgoingFailurePercent > 0 || c.OutgoingP95Ms > 0 }

// WatchesOctane reports whether the channel alerts about Octane at all.
func (c Channel) WatchesOctane() bool {
	return c.OctaneStuck || c.OctaneSaturated || c.OctaneLeak || c.OctaneCrashes > 0
}

// WatchesQueues reports whether the channel alerts about queue sizes at all.
func (c Channel) WatchesQueues() bool { return c.QueueWaitMinutes > 0 || c.QueueWaitingJobs > 0 }

// WatchesWorkers reports whether the channel alerts about queues without workers.
func (c Channel) WatchesWorkers() bool { return c.QueueNoWorkerMinutes > 0 }

// OutgoingP95Limits are the p95 durations a channel can alert on, in
// milliseconds. Each is a bound of JobBucketBounds: durations are stored in
// those buckets, so only these can be checked exactly.
var OutgoingP95Limits = []int64{250, 500, 1000, 2500, 5000, 10_000, 30_000, 60_000}

// TypeLabel names how the channel delivers, for the dashboard.
func (c Channel) TypeLabel() string {
	switch {
	case c.Kind == ChannelWebhook:
		return "Webhook"
	case c.Config.EmailProvider() == ProviderResend:
		return "Email via Resend"
	}
	return "Email via SMTP"
}

// HasSecret reports whether a sealed secret is stored.
func (c Channel) HasSecret() bool { return len(c.Secret) > 0 }

// Matches reports whether an event from this project and environment is in
// the channel's scope.
func (c Channel) Matches(projectID int64, environment string) bool {
	if c.ProjectID != 0 && c.ProjectID != projectID {
		return false
	}
	if len(c.Environments) == 0 {
		return true
	}
	for _, e := range c.Environments {
		if e == environment {
			return true
		}
	}
	return false
}

// Limits on channel settings.
const (
	MaxChannelNameLen  = 100
	MaxRecipients      = 20
	MaxCooldownMinutes = 7 * 24 * 60
	MaxThresholdWindow = 24 * 60
	MaxThresholdCount  = 1_000_000

	DefaultOutgoingMinCalls = 20
	MaxOutgoingMinCalls     = 1_000_000

	DefaultOctaneCrashes = 5
	MaxOctaneCrashes     = 10_000

	DefaultQueueWaitMinutes = 15
	MaxQueueWaitMinutes     = 7 * 24 * 60
	MaxQueueWaitingJobs     = 100_000_000

	DefaultQueueNoWorkerMinutes = 5
	MaxQueueNoWorkerMinutes     = 24 * 60
)

// NormalizeChannel trims and checks a channel's settings. It doesn't look
// at the secret.
func NormalizeChannel(c *Channel) error {
	c.Name = strings.Join(strings.Fields(c.Name), " ")
	switch {
	case c.Name == "":
		return invalid("Channel name is required.")
	case len([]rune(c.Name)) > MaxChannelNameLen:
		return invalid("Channel name must be at most %d characters.", MaxChannelNameLen)
	}
	cfg := &c.Config
	switch c.Kind {
	case ChannelEmail:
		cfg.URL = ""
		cfg.Provider = cfg.EmailProvider()
		switch cfg.Provider {
		case ProviderSMTP:
			if err := normalizeSMTP(cfg); err != nil {
				return err
			}
		case ProviderResend:
			cfg.Host, cfg.Port, cfg.Security, cfg.Username = "", 0, "", ""
		default:
			return invalid("Choose SMTP or Resend to send the email.")
		}
		from, err := mail.ParseAddress(strings.TrimSpace(cfg.From))
		if err != nil {
			return invalid("The From address isn't a valid email address.")
		}
		cfg.From = from.String()
		var to []string
		for _, raw := range cfg.To {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			a, err := mail.ParseAddress(raw)
			if err != nil {
				return invalid("%q isn't a valid email address.", raw)
			}
			to = append(to, a.Address)
		}
		if len(to) == 0 {
			return invalid("Add at least one recipient.")
		}
		if len(to) > MaxRecipients {
			return invalid("A channel can have at most %d recipients.", MaxRecipients)
		}
		cfg.To = to
	case ChannelWebhook:
		*cfg = ChannelConfig{URL: strings.TrimSpace(cfg.URL)}
		u, err := url.Parse(cfg.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(cfg.URL) > 2000 {
			return invalid("The webhook URL must be a full http:// or https:// URL.")
		}
		if u.User != nil {
			return invalid("Don't put credentials in the webhook URL; requests are signed with the channel's secret instead.")
		}
	default:
		return invalid("Unknown channel type.")
	}
	if c.Cooldown < 1 || c.Cooldown > MaxCooldownMinutes {
		return invalid("Cooldown must be between 1 minute and 7 days.")
	}
	if c.ThresholdCount < 0 || c.ThresholdCount > MaxThresholdCount {
		return invalid("The occurrence threshold must be between 0 (off) and %d.", MaxThresholdCount)
	}
	if c.ThresholdCount > 0 && (c.ThresholdWindow < 1 || c.ThresholdWindow > MaxThresholdWindow) {
		return invalid("The threshold window must be between 1 minute and 24 hours.")
	}
	if c.ThresholdWindow < 1 {
		c.ThresholdWindow = 60
	}
	if c.OutgoingFailurePercent < 0 || c.OutgoingFailurePercent > 100 {
		return invalid("The outgoing failure rate must be between 0 (off) and 100 percent.")
	}
	if c.OutgoingP95Ms != 0 && !slices.Contains(OutgoingP95Limits, c.OutgoingP95Ms) {
		return invalid("Choose the outgoing p95 limit from the list.")
	}
	if c.OutgoingMinCalls < 0 || c.OutgoingMinCalls > MaxOutgoingMinCalls || (c.WatchesOutgoing() && c.OutgoingMinCalls == 0) {
		return invalid("The minimum number of outgoing calls must be between 1 and %d.", MaxOutgoingMinCalls)
	}
	if c.OutgoingMinCalls == 0 {
		c.OutgoingMinCalls = DefaultOutgoingMinCalls
	}
	if c.OctaneCrashes < 0 || c.OctaneCrashes > MaxOctaneCrashes {
		return invalid("The number of Octane crashes must be between 0 (off) and %d.", MaxOctaneCrashes)
	}
	if c.QueueWaitMinutes < 0 || c.QueueWaitMinutes > MaxQueueWaitMinutes {
		return invalid("The longest queue wait must be between 0 (off) and %d minutes (7 days).", MaxQueueWaitMinutes)
	}
	if c.QueueWaitingJobs < 0 || c.QueueWaitingJobs > MaxQueueWaitingJobs {
		return invalid("The number of waiting jobs must be between 0 (off) and %d.", MaxQueueWaitingJobs)
	}
	if c.QueueNoWorkerMinutes < 0 || c.QueueNoWorkerMinutes > MaxQueueNoWorkerMinutes {
		return invalid("The time without a worker must be between 0 (off) and %d minutes (a day).", MaxQueueNoWorkerMinutes)
	}
	if !c.OnNewIssue && !c.OnRegression && !c.OnQueueFailure && c.ThresholdCount == 0 && !c.WatchesOutgoing() && !c.WatchesOctane() && !c.WatchesQueues() && !c.WatchesWorkers() {
		return invalid("Turn on at least one trigger.")
	}
	return nil
}

func normalizeSMTP(cfg *ChannelConfig) error {
	cfg.Host = strings.TrimSpace(cfg.Host)
	cfg.Username = strings.TrimSpace(cfg.Username)
	if cfg.Host == "" || strings.ContainsAny(cfg.Host, " /:") {
		return invalid("Enter the SMTP server's host name, such as smtp.example.com.")
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return invalid("SMTP port must be between 1 and 65535.")
	}
	switch cfg.Security {
	case SMTPStartTLS, SMTPTLS, SMTPNone:
		return nil
	}
	return invalid("Choose STARTTLS, TLS or no encryption.")
}

const channelColumns = `id, name, kind, enabled, config, secret, COALESCE(project_id, 0), environments,
	on_new_issue, on_regression, on_queue_failure, threshold_count, threshold_window_minutes,
	outgoing_failure_percent, outgoing_p95_ms, outgoing_min_calls, octane_stuck, octane_saturated, octane_leak, octane_crashes,
	queue_wait_minutes, queue_waiting_jobs, queue_no_worker_minutes, cooldown_minutes, created_at, updated_at`

func scanChannel(row interface{ Scan(...any) error }) (Channel, error) {
	var (
		c                Channel
		config, envs     string
		created, updated int64
	)
	err := row.Scan(&c.ID, &c.Name, &c.Kind, &c.Enabled, &config, &c.Secret, &c.ProjectID, &envs,
		&c.OnNewIssue, &c.OnRegression, &c.OnQueueFailure, &c.ThresholdCount, &c.ThresholdWindow,
		&c.OutgoingFailurePercent, &c.OutgoingP95Ms, &c.OutgoingMinCalls,
		&c.OctaneStuck, &c.OctaneSaturated, &c.OctaneLeak, &c.OctaneCrashes,
		&c.QueueWaitMinutes, &c.QueueWaitingJobs, &c.QueueNoWorkerMinutes, &c.Cooldown, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Channel{}, ErrNotFound
	}
	if err != nil {
		return Channel{}, err
	}
	if err := json.Unmarshal([]byte(config), &c.Config); err != nil {
		return Channel{}, err
	}
	if envs != "" {
		c.Environments = strings.Split(envs, ",")
	}
	c.CreatedAt, c.UpdatedAt = fromMs(created), fromMs(updated)
	return c, nil
}

func channelArgs(c Channel) (config string, project any, envs string, err error) {
	b, err := json.Marshal(c.Config)
	if err != nil {
		return "", nil, "", err
	}
	if c.ProjectID > 0 {
		project = c.ProjectID
	}
	return string(b), project, strings.Join(c.Environments, ","), nil
}

// CreateChannel stores a new channel. Callers run NormalizeChannel first.
func (s *Store) CreateChannel(ctx context.Context, c Channel) (int64, error) {
	config, project, envs, err := channelArgs(c)
	if err != nil {
		return 0, err
	}
	now := s.nowMs()
	res, err := s.writer.ExecContext(ctx,
		`INSERT INTO notification_channels (name, kind, enabled, config, secret, project_id, environments,
		   on_new_issue, on_regression, on_queue_failure, threshold_count, threshold_window_minutes,
		   outgoing_failure_percent, outgoing_p95_ms, outgoing_min_calls, octane_stuck, octane_saturated, octane_leak, octane_crashes,
		   queue_wait_minutes, queue_waiting_jobs, queue_no_worker_minutes, cooldown_minutes, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.Name, c.Kind, c.Enabled, config, c.Secret, project, envs,
		c.OnNewIssue, c.OnRegression, c.OnQueueFailure, c.ThresholdCount, c.ThresholdWindow,
		c.OutgoingFailurePercent, c.OutgoingP95Ms, c.OutgoingMinCalls,
		c.OctaneStuck, c.OctaneSaturated, c.OctaneLeak, c.OctaneCrashes,
		c.QueueWaitMinutes, c.QueueWaitingJobs, c.QueueNoWorkerMinutes, c.Cooldown, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateChannel saves a channel's settings. The stored secret is replaced
// only when replaceSecret is true; the kind never changes.
func (s *Store) UpdateChannel(ctx context.Context, c Channel, replaceSecret bool) error {
	config, project, envs, err := channelArgs(c)
	if err != nil {
		return err
	}
	query := `UPDATE notification_channels SET name = ?, enabled = ?, config = ?, project_id = ?, environments = ?,
	            on_new_issue = ?, on_regression = ?, on_queue_failure = ?, threshold_count = ?,
	            threshold_window_minutes = ?, outgoing_failure_percent = ?, outgoing_p95_ms = ?, outgoing_min_calls = ?,
	            octane_stuck = ?, octane_saturated = ?, octane_leak = ?, octane_crashes = ?,
	            queue_wait_minutes = ?, queue_waiting_jobs = ?, queue_no_worker_minutes = ?, cooldown_minutes = ?, updated_at = ?`
	args := []any{c.Name, c.Enabled, config, project, envs, c.OnNewIssue, c.OnRegression, c.OnQueueFailure,
		c.ThresholdCount, c.ThresholdWindow, c.OutgoingFailurePercent, c.OutgoingP95Ms, c.OutgoingMinCalls,
		c.OctaneStuck, c.OctaneSaturated, c.OctaneLeak, c.OctaneCrashes,
		c.QueueWaitMinutes, c.QueueWaitingJobs, c.QueueNoWorkerMinutes, c.Cooldown, s.nowMs()}
	if replaceSecret {
		query += `, secret = ?`
		args = append(args, c.Secret)
	}
	args = append(args, c.ID)
	return s.execOne(ctx, query+` WHERE id = ?`, args...)
}

// SetChannelEnabled turns a channel on or off.
func (s *Store) SetChannelEnabled(ctx context.Context, id int64, enabled bool) error {
	return s.execOne(ctx, `UPDATE notification_channels SET enabled = ?, updated_at = ? WHERE id = ?`, enabled, s.nowMs(), id)
}

// DeleteChannel removes a channel and its delivery history.
func (s *Store) DeleteChannel(ctx context.Context, id int64) error {
	return s.execOne(ctx, `DELETE FROM notification_channels WHERE id = ?`, id)
}

// Channel returns one channel.
func (s *Store) Channel(ctx context.Context, id int64) (Channel, error) {
	return scanChannel(s.reader.QueryRowContext(ctx, `SELECT `+channelColumns+` FROM notification_channels WHERE id = ?`, id))
}

// Channels lists every channel, by name.
func (s *Store) Channels(ctx context.Context) ([]Channel, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+channelColumns+` FROM notification_channels ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Channel
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---- delivery history ----

// Notification is one alert for one channel, and its delivery state.
type Notification struct {
	ID            int64
	ChannelID     int64
	IssueID       int64 // 0 when the alert isn't about an issue
	ProjectID     int64
	Trigger       string
	Status        string
	Subject       string
	Payload       string // JSON message
	Attempts      int
	NextAttemptAt time.Time
	LastError     string
	CreatedAt     time.Time
	SentAt        time.Time
	// Joined for lists.
	ChannelName string
	ChannelKind string
}

// InsertNotification records a pending alert, due immediately.
func (s *Store) InsertNotification(ctx context.Context, n Notification) (int64, error) {
	now := s.nowMs()
	var issue, project any
	if n.IssueID > 0 {
		issue = n.IssueID
	}
	if n.ProjectID > 0 {
		project = n.ProjectID
	}
	res, err := s.writer.ExecContext(ctx,
		`INSERT INTO notification_history (channel_id, issue_id, project_id, trigger, status, subject, payload,
		                                   attempts, next_attempt_at, created_at)
		 VALUES (?, ?, ?, ?, 'pending', ?, ?, 0, ?, ?)`,
		n.ChannelID, issue, project, n.Trigger, n.Subject, n.Payload, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

const notificationColumns = `h.id, h.channel_id, COALESCE(h.issue_id, 0), COALESCE(h.project_id, 0), h.trigger, h.status,
	h.subject, h.payload, h.attempts, COALESCE(h.next_attempt_at, 0), COALESCE(h.last_error, ''), h.created_at,
	COALESCE(h.sent_at, 0), c.name, c.kind`

func scanNotification(row interface{ Scan(...any) error }) (Notification, error) {
	var (
		n                   Notification
		next, created, sent int64
	)
	err := row.Scan(&n.ID, &n.ChannelID, &n.IssueID, &n.ProjectID, &n.Trigger, &n.Status, &n.Subject, &n.Payload,
		&n.Attempts, &next, &n.LastError, &created, &sent, &n.ChannelName, &n.ChannelKind)
	if errors.Is(err, sql.ErrNoRows) {
		return Notification{}, ErrNotFound
	}
	n.NextAttemptAt, n.CreatedAt, n.SentAt = fromMs(next), fromMs(created), fromMs(sent)
	if next == 0 {
		n.NextAttemptAt = time.Time{}
	}
	if sent == 0 {
		n.SentAt = time.Time{}
	}
	return n, err
}

// Notification returns one history row.
func (s *Store) Notification(ctx context.Context, id int64) (Notification, error) {
	return scanNotification(s.reader.QueryRowContext(ctx,
		`SELECT `+notificationColumns+` FROM notification_history h JOIN notification_channels c ON c.id = h.channel_id
		  WHERE h.id = ?`, id))
}

// DueNotifications returns pending alerts whose next attempt is due, oldest first.
func (s *Store) DueNotifications(ctx context.Context, now time.Time, limit int) ([]int64, error) {
	rows, err := s.reader.QueryContext(ctx,
		`SELECT id FROM notification_history WHERE status = 'pending' AND next_attempt_at <= ?
		  ORDER BY next_attempt_at, id LIMIT ?`, now.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// MarkNotificationSent records a successful delivery.
func (s *Store) MarkNotificationSent(ctx context.Context, id int64, attempts int) error {
	now := s.nowMs()
	return s.execOne(ctx,
		`UPDATE notification_history SET status = 'sent', attempts = ?, sent_at = ?, next_attempt_at = NULL, last_error = NULL
		  WHERE id = ?`, attempts, now, id)
}

// MarkNotificationRetry records a failed attempt that will be retried at next.
func (s *Store) MarkNotificationRetry(ctx context.Context, id int64, attempts int, next time.Time, lastErr string) error {
	return s.execOne(ctx,
		`UPDATE notification_history SET status = 'pending', attempts = ?, next_attempt_at = ?, last_error = ? WHERE id = ?`,
		attempts, next.UnixMilli(), truncateError(lastErr), id)
}

// MarkNotificationFailed records a delivery that has used up its attempts.
func (s *Store) MarkNotificationFailed(ctx context.Context, id int64, attempts int, lastErr string) error {
	return s.execOne(ctx,
		`UPDATE notification_history SET status = 'failed', attempts = ?, next_attempt_at = NULL, last_error = ? WHERE id = ?`,
		attempts, truncateError(lastErr), id)
}

// RequeueNotification makes a failed delivery pending again, due now.
func (s *Store) RequeueNotification(ctx context.Context, id int64) error {
	return s.execOne(ctx,
		`UPDATE notification_history SET status = 'pending', next_attempt_at = ? WHERE id = ? AND status = 'failed'`,
		s.nowMs(), id)
}

func truncateError(msg string) string {
	if r := []rune(msg); len(r) > 500 {
		return string(r[:500]) + "…"
	}
	return msg
}

// NotificationFilter selects history rows. Zero values mean "any".
type NotificationFilter struct {
	ChannelID int64
	Status    string
	Limit     int
	Offset    int
}

// ListNotifications returns history rows, newest first.
func (s *Store) ListNotifications(ctx context.Context, f NotificationFilter) ([]Notification, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	query := `SELECT ` + notificationColumns + ` FROM notification_history h JOIN notification_channels c ON c.id = h.channel_id`
	var (
		where []string
		args  []any
	)
	if f.ChannelID > 0 {
		where, args = append(where, "h.channel_id = ?"), append(args, f.ChannelID)
	}
	switch f.Status {
	case NotificationPending, NotificationSent, NotificationFailed:
		where, args = append(where, "h.status = ?"), append(args, f.Status)
	}
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	args = append(args, f.Limit, max(0, f.Offset))
	rows, err := s.reader.QueryContext(ctx, query+` ORDER BY h.created_at DESC, h.id DESC LIMIT ? OFFSET ?`, args...) //nolint:gosec // G202: constant fragments, bound values
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Notification
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// LastDelivery is the state of a channel's newest alert.
type LastDelivery struct {
	Status    string
	Attempts  int
	LastError string
	CreatedAt time.Time
}

// LastDeliveries returns the newest alert of every channel that has one.
func (s *Store) LastDeliveries(ctx context.Context) (map[int64]LastDelivery, error) {
	rows, err := s.reader.QueryContext(ctx,
		`SELECT c.id, h.status, h.attempts, COALESCE(h.last_error, ''), h.created_at
		   FROM notification_channels c
		   JOIN notification_history h ON h.id = (
		        SELECT id FROM notification_history WHERE channel_id = c.id ORDER BY created_at DESC, id DESC LIMIT 1)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]LastDelivery{}
	for rows.Next() {
		var (
			id, created int64
			d           LastDelivery
		)
		if err := rows.Scan(&id, &d.Status, &d.Attempts, &d.LastError, &created); err != nil {
			return nil, err
		}
		d.CreatedAt = fromMs(created)
		out[id] = d
	}
	return out, rows.Err()
}

// NotificationCounts summarises deliveries.
type NotificationCounts struct {
	Sent, Failed, Pending int64
}

// Total is every delivery, whatever became of it.
func (c NotificationCounts) Total() int64 { return c.Sent + c.Failed + c.Pending }

func (c *NotificationCounts) add(status string, n int64) {
	switch status {
	case NotificationSent:
		c.Sent += n
	case NotificationFailed:
		c.Failed += n
	case NotificationPending:
		c.Pending += n
	}
}

// NotificationDay is one day of deliveries, by the day the alert was raised.
type NotificationDay struct {
	Day time.Time
	NotificationCounts
}

// NotificationActivity is what the channels sent over some days.
type NotificationActivity struct {
	NotificationCounts
	Days     []NotificationDay            // oldest first, empty days included
	Triggers map[string]int64             // alerts by trigger
	Channels map[int64]NotificationCounts // channels without any are left out
}

// NotificationActivity totals the alerts of the last `days` days (UTC), of
// one channel or, with channelID 0, of all of them.
func (s *Store) NotificationActivity(ctx context.Context, channelID int64, days int) (NotificationActivity, error) {
	first := s.now().UTC().UnixMilli()/dayMs - int64(days) + 1
	out := NotificationActivity{
		Days: make([]NotificationDay, days), Triggers: map[string]int64{}, Channels: map[int64]NotificationCounts{},
	}
	for i := range out.Days {
		out.Days[i].Day = fromMs((first + int64(i)) * dayMs)
	}
	query, args := `SELECT created_at / ?, channel_id, trigger, status, COUNT(*) FROM notification_history WHERE created_at >= ?`, []any{int64(dayMs), first * dayMs}
	if channelID > 0 {
		query, args = query+` AND channel_id = ?`, append(args, channelID)
	}
	rows, err := s.reader.QueryContext(ctx, query+` GROUP BY 1, 2, 3, 4`, args...)
	if err != nil {
		return out, fmt.Errorf("alert activity: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			day, channel, n int64
			trigger, status string
		)
		if err := rows.Scan(&day, &channel, &trigger, &status, &n); err != nil {
			return out, fmt.Errorf("alert activity: %w", err)
		}
		if i := day - first; i < int64(days) {
			out.Days[i].add(status, n)
		}
		out.add(status, n)
		out.Triggers[trigger] += n
		c := out.Channels[channel]
		c.add(status, n)
		out.Channels[channel] = c
	}
	return out, rows.Err()
}

// AlertedIssue is an issue and how many alerts it raised.
type AlertedIssue struct {
	ID     int64
	Title  string // the job's class, or the exception's
	Alerts int64
}

// AlertedIssues returns the issues that raised most alerts in the last
// `days` days (UTC), over every channel.
func (s *Store) AlertedIssues(ctx context.Context, days, limit int) ([]AlertedIssue, error) {
	since := (s.now().UTC().UnixMilli()/dayMs - int64(days) + 1) * dayMs
	rows, err := s.reader.QueryContext(ctx,
		`SELECT i.id, COALESCE(NULLIF(i.job_name, ''), i.exception_type), a.n
		   FROM (SELECT issue_id, COUNT(*) AS n FROM notification_history
		          WHERE created_at >= ? AND issue_id IS NOT NULL
		          GROUP BY issue_id ORDER BY n DESC, issue_id DESC LIMIT ?) a
		   JOIN issues i ON i.id = a.issue_id ORDER BY a.n DESC, i.id DESC`, since, limit)
	if err != nil {
		return nil, fmt.Errorf("alerted issues: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []AlertedIssue
	for rows.Next() {
		var i AlertedIssue
		if err := rows.Scan(&i.ID, &i.Title, &i.Alerts); err != nil {
			return nil, fmt.Errorf("alerted issues: %w", err)
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// AlertKey identifies alerts for cooldown purposes.
type AlertKey struct {
	ChannelID int64
	IssueID   int64
	Trigger   string
}

// RecentAlerts returns the latest alert time for each channel, issue and
// trigger since a time, to seed the cooldown cache after a restart.
func (s *Store) RecentAlerts(ctx context.Context, since time.Time) (map[AlertKey]time.Time, error) {
	rows, err := s.reader.QueryContext(ctx,
		`SELECT channel_id, issue_id, trigger, MAX(created_at) FROM notification_history
		  WHERE created_at >= ? AND issue_id IS NOT NULL GROUP BY 1, 2, 3`, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[AlertKey]time.Time{}
	for rows.Next() {
		var (
			k  AlertKey
			at int64
		)
		if err := rows.Scan(&k.ChannelID, &k.IssueID, &k.Trigger, &at); err != nil {
			return nil, err
		}
		out[k] = fromMs(at)
	}
	return out, rows.Err()
}

// IssueEventsSince counts an issue's events that occurred at or after a time.
func (s *Store) IssueEventsSince(ctx context.Context, issueID int64, since time.Time) (int64, error) {
	var n int64
	err := s.reader.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM events WHERE issue_id = ? AND occurred_at >= ?`, issueID, since.UnixMilli()).Scan(&n)
	return n, err
}
