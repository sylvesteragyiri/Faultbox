package dashboard

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/notify"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// channelForm is the channel editor's state, re-rendered on validation
// errors. The SMTP password and the Resend API key are never sent back to the browser.
type channelForm struct {
	ID              int64
	Kind            string
	Name            string
	Enabled         bool
	Project         string
	Environments    string
	OnNewIssue      bool
	OnRegression    bool
	OnQueueFailure  bool
	ThresholdCount  string
	ThresholdWindow string
	OutgoingPercent string
	OutgoingP95     string // milliseconds; "0" is off
	OutgoingCalls   string
	OctaneStuck     bool
	OctaneSaturated bool
	OctaneLeak      bool
	OctaneCrashes   string
	QueueWait       string // minutes; "0" is off
	QueueJobs       string
	QueueNoWorker   string // minutes; "0" is off
	Cooldown        string
	// Email
	Provider string
	Host     string
	Port     string
	Security string
	Username string
	From     string
	To       string
	// Webhook
	URL string

	// SecretOf is the email provider the stored secret belongs to; empty when
	// there is none. A secret is never carried over to another provider.
	SecretOf string
	Error    string
}

// HasPassword reports whether an SMTP password is stored.
func (f channelForm) HasPassword() bool { return f.SecretOf == store.ProviderSMTP }

// HasAPIKey reports whether a Resend API key is stored.
func (f channelForm) HasAPIKey() bool { return f.SecretOf == store.ProviderResend }

func secretOf(c store.Channel) string {
	if c.Kind != store.ChannelEmail || !c.HasSecret() {
		return ""
	}
	return c.Config.EmailProvider()
}

func newChannelForm(kind string) channelForm {
	f := channelForm{
		Kind: kind, Enabled: true, OnNewIssue: true, OnRegression: true, OnQueueFailure: true,
		ThresholdCount: "0", ThresholdWindow: "60", Cooldown: "30",
		OutgoingPercent: "0", OutgoingP95: "0", OutgoingCalls: strconv.Itoa(store.DefaultOutgoingMinCalls),
		OctaneStuck: true, OctaneSaturated: true, OctaneLeak: true, OctaneCrashes: strconv.Itoa(store.DefaultOctaneCrashes),
		QueueWait: strconv.Itoa(store.DefaultQueueWaitMinutes), QueueJobs: "0", QueueNoWorker: strconv.Itoa(store.DefaultQueueNoWorkerMinutes),
	}
	if kind == store.ChannelEmail {
		f.Provider, f.Port, f.Security = store.ProviderSMTP, "587", store.SMTPStartTLS
	}
	return f
}

func formFromChannel(c store.Channel) channelForm {
	f := channelForm{
		ID: c.ID, Kind: c.Kind, Name: c.Name, Enabled: c.Enabled,
		Environments: strings.Join(c.Environments, ", "),
		OnNewIssue:   c.OnNewIssue, OnRegression: c.OnRegression, OnQueueFailure: c.OnQueueFailure,
		ThresholdCount: strconv.Itoa(c.ThresholdCount), ThresholdWindow: strconv.Itoa(c.ThresholdWindow),
		OutgoingPercent: strconv.Itoa(c.OutgoingFailurePercent), OutgoingP95: strconv.FormatInt(c.OutgoingP95Ms, 10),
		OutgoingCalls: strconv.Itoa(c.OutgoingMinCalls),
		OctaneStuck:   c.OctaneStuck, OctaneSaturated: c.OctaneSaturated, OctaneLeak: c.OctaneLeak, OctaneCrashes: strconv.Itoa(c.OctaneCrashes),
		QueueWait: strconv.Itoa(c.QueueWaitMinutes), QueueJobs: strconv.Itoa(c.QueueWaitingJobs),
		QueueNoWorker: strconv.Itoa(c.QueueNoWorkerMinutes),
		Cooldown:      strconv.Itoa(c.Cooldown),
		Host:          c.Config.Host, Security: c.Config.Security, Username: c.Config.Username,
		From: c.Config.From, To: strings.Join(c.Config.To, ", "), URL: c.Config.URL,
		SecretOf: secretOf(c),
	}
	if c.Kind == store.ChannelEmail {
		f.Provider = c.Config.EmailProvider()
		if f.Provider != store.ProviderSMTP {
			f.Port, f.Security = "587", store.SMTPStartTLS // ready for a switch to SMTP
		}
	}
	if c.ProjectID > 0 {
		f.Project = strconv.FormatInt(c.ProjectID, 10)
	}
	if c.Config.Port > 0 {
		f.Port = strconv.Itoa(c.Config.Port)
	}
	return f
}

func parseChannelForm(r *http.Request, kind string) channelForm {
	v := r.PostFormValue
	f := channelForm{
		Kind: kind, Name: v("name"), Enabled: v("enabled") == "1",
		Project: v("project"), Environments: v("environments"),
		OnNewIssue: v("on_new_issue") == "1", OnRegression: v("on_regression") == "1",
		OnQueueFailure: v("on_queue_failure") == "1",
		ThresholdCount: strings.TrimSpace(v("threshold_count")), ThresholdWindow: strings.TrimSpace(v("threshold_window")),
		OutgoingPercent: strings.TrimSpace(v("outgoing_failure_percent")), OutgoingP95: strings.TrimSpace(v("outgoing_p95_ms")),
		OutgoingCalls: strings.TrimSpace(v("outgoing_min_calls")),
		OctaneStuck:   v("octane_stuck") == "1", OctaneSaturated: v("octane_saturated") == "1", OctaneLeak: v("octane_leak") == "1",
		OctaneCrashes: strings.TrimSpace(v("octane_crashes")),
		QueueWait:     strings.TrimSpace(v("queue_wait_minutes")), QueueJobs: strings.TrimSpace(v("queue_waiting_jobs")),
		QueueNoWorker: strings.TrimSpace(v("queue_no_worker_minutes")),
		Cooldown:      strings.TrimSpace(v("cooldown")),
		Host:          v("host"), Port: strings.TrimSpace(v("port")), Security: v("security"), Username: v("username"),
		From: v("from"), To: v("to"), URL: v("url"),
	}
	if kind == store.ChannelEmail {
		if f.Provider = v("provider"); f.Provider == "" {
			f.Provider = store.ProviderSMTP
		}
		// The browser leaves out the fields of the provider that isn't chosen.
		if f.Provider != store.ProviderSMTP {
			f.Port, f.Security = "587", store.SMTPStartTLS
		}
	}
	return f
}

// emailSecret reads the submitted SMTP password or Resend API key. replace is
// false when the stored secret stays as it is.
func (f channelForm) emailSecret(r *http.Request) (plain string, replace bool, err error) {
	if f.Provider == store.ProviderResend {
		key := strings.TrimSpace(r.PostFormValue("api_key"))
		switch {
		case key == "" && f.HasAPIKey():
			return "", false, nil
		case key == "":
			return "", false, &store.ValidationError{Msg: "Enter a Resend API key."}
		case !resendKeyRe.MatchString(key):
			return "", false, &store.ValidationError{Msg: "That isn't a Resend API key. Keys start with re_."}
		}
		return key, true, nil
	}
	if pw := r.PostFormValue("password"); pw != "" {
		return pw, true, nil
	}
	return "", r.PostFormValue("clear_password") == "1" || f.HasAPIKey(), nil
}

var resendKeyRe = regexp.MustCompile(`^re_[A-Za-z0-9_-]{1,250}$`)

// channel turns the form into a validated channel, without its secret.
func (f channelForm) channel() (store.Channel, error) {
	num := func(s, field string) (int, error) {
		if s == "" {
			return 0, nil
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0, &store.ValidationError{Msg: field + " must be a whole number."}
		}
		return n, nil
	}
	c := store.Channel{
		ID: f.ID, Kind: f.Kind, Name: f.Name, Enabled: f.Enabled,
		OnNewIssue: f.OnNewIssue, OnRegression: f.OnRegression, OnQueueFailure: f.OnQueueFailure,
		OctaneStuck: f.OctaneStuck, OctaneSaturated: f.OctaneSaturated, OctaneLeak: f.OctaneLeak,
	}
	var err error
	if c.ThresholdCount, err = num(f.ThresholdCount, "The occurrence threshold"); err != nil {
		return c, err
	}
	if c.ThresholdWindow, err = num(f.ThresholdWindow, "The threshold window"); err != nil {
		return c, err
	}
	if c.OutgoingFailurePercent, err = num(f.OutgoingPercent, "The outgoing failure rate"); err != nil {
		return c, err
	}
	p95, err := num(f.OutgoingP95, "The outgoing p95 limit")
	if err != nil {
		return c, err
	}
	c.OutgoingP95Ms = int64(p95)
	if c.OutgoingMinCalls, err = num(f.OutgoingCalls, "The minimum number of outgoing calls"); err != nil {
		return c, err
	}
	if c.OctaneCrashes, err = num(f.OctaneCrashes, "The number of Octane crashes"); err != nil {
		return c, err
	}
	if c.QueueWaitMinutes, err = num(f.QueueWait, "The longest queue wait"); err != nil {
		return c, err
	}
	if c.QueueWaitingJobs, err = num(f.QueueJobs, "The number of waiting jobs"); err != nil {
		return c, err
	}
	if c.QueueNoWorkerMinutes, err = num(f.QueueNoWorker, "The time without a worker"); err != nil {
		return c, err
	}
	if c.Cooldown, err = num(f.Cooldown, "The cooldown"); err != nil {
		return c, err
	}
	if f.Project != "" {
		if c.ProjectID, err = strconv.ParseInt(f.Project, 10, 64); err != nil {
			return c, &store.ValidationError{Msg: "Choose a project from the list."}
		}
	}
	if c.Environments, err = store.NormalizeEnvironments(f.Environments); err != nil {
		return c, err
	}
	c.Config = store.ChannelConfig{Host: f.Host, Security: f.Security, Username: f.Username, From: f.From, URL: f.URL}
	if f.Kind == store.ChannelEmail {
		c.Config.Provider = f.Provider
		if c.Config.Port, err = num(f.Port, "The SMTP port"); err != nil {
			return c, err
		}
		c.Config.To = strings.FieldsFunc(f.To, func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == '\r' })
	}
	return c, store.NormalizeChannel(&c)
}

func (h *Handler) notifier() Notifier { return h.opts.Notifier }

// ---- list ----

func (h *Handler) notificationsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	channels, err := h.store.Channels(ctx)
	if err != nil {
		h.serverError(w, err)
		return
	}
	names, _, err := h.projectNames(r)
	if err != nil {
		h.serverError(w, err)
		return
	}
	form := parseAlertForm(r, channels)
	// One more than a page holds tells whether there is another.
	history, err := h.store.ListNotifications(ctx, store.NotificationFilter{
		ChannelID: form.Channel, Status: form.Status, Limit: historyLimit + 1, Offset: (form.Page - 1) * historyLimit,
	})
	if err != nil {
		h.serverError(w, err)
		return
	}
	next := len(history) > historyLimit
	history = history[:min(len(history), historyLimit)]
	activity, err := h.store.NotificationActivity(ctx, 0, alertDays)
	if err != nil {
		h.serverError(w, err)
		return
	}
	noisy, err := h.store.AlertedIssues(ctx, alertDays, 5)
	if err != nil {
		h.serverError(w, err)
		return
	}
	last, err := h.store.LastDeliveries(ctx)
	if err != nil {
		h.serverError(w, err)
		return
	}
	enabled, failing := 0, 0
	rows := make([]channelRow, len(channels))
	for i, c := range channels {
		rows[i] = channelRow{Channel: c, Scope: "All projects", AlertsOn: channelAlerts(c), Last: last[c.ID], Counts: activity.Channels[c.ID]}
		if c.ProjectID > 0 {
			rows[i].Scope = names[c.ProjectID]
		}
		if c.Enabled {
			enabled++
			if rows[i].Last.LastError != "" {
				failing++
			}
		}
	}
	pg := h.newPage(r, "Alerts", "notifications", map[string]any{
		"Form":     form,
		"Channels": rows,
		"Enabled":  enabled,
		"Failing":  failing,
		"Days":     alertDays,
		"Activity": activity,
		"Chart":    newDeliveriesChart(activity.Days),
		"Reasons":  alertReasons(activity.Triggers),
		"Noisy":    noisy,
		"History":  deliveryRows(history),
		"First":    (form.Page-1)*historyLimit + 1,
		"Through":  (form.Page-1)*historyLimit + len(history),
		"HasNext":  next,
		"Waiting":  deliveryDue(history, time.Now()),
	})
	pg.Flash = notificationFlash(r.URL.Query().Get("done"))
	h.render(w, http.StatusOK, "notifications", "", pg)
}

const (
	// historyLimit is how many deliveries a page of the history lists.
	historyLimit = 50
	// channelHistoryLimit is how many a channel's own page lists.
	channelHistoryLimit = 20
	// alertDays is how many days of alerts the charts show.
	alertDays = 30
)

// alertForm is the state of the delivery history: its filters and page.
type alertForm struct {
	Status      string // "" for any
	Channel     int64  // 0 for every channel
	ChannelName string
	Page        int
}

func parseAlertForm(r *http.Request, channels []store.Channel) alertForm {
	q := r.URL.Query()
	f := alertForm{}
	switch s := q.Get("status"); s {
	case store.NotificationPending, store.NotificationSent, store.NotificationFailed:
		f.Status = s
	}
	id, _ := strconv.ParseInt(q.Get("channel"), 10, 64)
	for _, c := range channels {
		if c.ID == id {
			f.Channel, f.ChannelName = c.ID, c.Name
		}
	}
	f.Page, _ = strconv.Atoi(q.Get("page"))
	f.Page = min(max(1, f.Page), 10_000)
	return f
}

// URL is the history as it is shown now.
func (f alertForm) URL() string {
	q := url.Values{}
	if f.Status != "" {
		q.Set("status", f.Status)
	}
	if f.Channel > 0 {
		q.Set("channel", strconv.FormatInt(f.Channel, 10))
	}
	if f.Page > 1 {
		q.Set("page", strconv.Itoa(f.Page))
	}
	if len(q) == 0 {
		return "/notifications"
	}
	return "/notifications?" + q.Encode()
}

// StatusURL, AllChannelsURL and PageURL change one thing and keep the rest.
func (f alertForm) StatusURL(status string) string { f.Status, f.Page = status, 1; return f.URL() }
func (f alertForm) AllChannelsURL() string         { f.Channel, f.Page = 0, 1; return f.URL() }
func (f alertForm) PageURL(page int) string        { f.Page = page; return f.URL() }

// channelRow is one channel in the Alerts page's table.
type channelRow struct {
	Channel  store.Channel
	Scope    string // the project's name
	AlertsOn string
	Last     store.LastDelivery // Status is empty before the first alert
	Counts   store.NotificationCounts
}

// Target is where the channel delivers. Of a webhook only the host shows:
// the path of a URL often holds a token.
func (r channelRow) Target() string {
	if r.Channel.Kind == store.ChannelEmail {
		return strings.Join(r.Channel.Config.To, ", ")
	}
	if u, err := url.Parse(r.Channel.Config.URL); err == nil {
		return u.Host
	}
	return ""
}

// channelAlerts lists what a channel alerts about, in words.
func channelAlerts(c store.Channel) string {
	var on []string
	add := func(yes bool, text string) {
		if yes {
			on = append(on, text)
		}
	}
	add(c.OnNewIssue, "new issues")
	add(c.OnRegression, "regressions")
	add(c.OnQueueFailure, "failed jobs")
	add(c.ThresholdCount > 0, fmt.Sprintf("%d+ events in %d min", c.ThresholdCount, c.ThresholdWindow))
	add(c.OutgoingFailurePercent > 0, fmt.Sprintf("host failing %d%%+", c.OutgoingFailurePercent))
	add(c.OutgoingP95Ms > 0, "host p95 over "+durationText(c.OutgoingP95Ms))
	add(c.WatchesOctane(), "Octane")
	add(c.QueueWaitMinutes > 0, "jobs waiting "+durationText(int64(c.QueueWaitMinutes)*60_000))
	add(c.QueueWaitingJobs > 0, compact(int64(c.QueueWaitingJobs))+"+ jobs waiting")
	add(c.QueueNoWorkerMinutes > 0, "queue without a worker "+durationText(int64(c.QueueNoWorkerMinutes)*60_000))
	text := strings.Join(on, ", ")
	if text == "" {
		return "Monitored servers only" // set on each server, for every channel that's on
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

// newDeliveriesChart draws alerts per day by what became of them.
func newDeliveriesChart(days []store.NotificationDay) BarChart {
	steps := make([]chartStep, len(days))
	for i, d := range days {
		steps[i] = chartStep{d.Day, []int64{d.Sent, d.Pending, d.Failed}}
	}
	c := newStackedChart(fmt.Sprintf("Alerts per day, last %d days", len(days)), steps, []Series{
		{Name: "Delivered", Class: "status-success"}, {Name: "Waiting", Class: "status-client"}, {Name: "Failed", Class: "status-failure"},
	}, jobChartW, requestChartH, dayScale)
	c.HideLegend = true // the card's heading is one
	return c
}

// alertReason is one trigger and how many alerts it raised.
type alertReason struct {
	Name   string
	Alerts int64
}

// alertReasons lists the triggers that fired, most alerts first.
func alertReasons(triggers map[string]int64) []alertReason {
	var out []alertReason
	for _, t := range []struct{ trigger, name string }{
		{store.TriggerNewIssue, "New issues"}, {store.TriggerRegression, "Regressions"},
		{store.TriggerQueueFailure, "Failed jobs"}, {store.TriggerThreshold, "Limits passed"}, {store.TriggerTest, "Tests"},
	} {
		if n := triggers[t.trigger]; n > 0 {
			out = append(out, alertReason{t.name, n})
		}
	}
	slices.SortStableFunc(out, func(a, b alertReason) int { return cmp.Compare(b.Alerts, a.Alerts) })
	return out
}

// deliveryRow is one delivery in a history table.
type deliveryRow struct {
	store.Notification
	Kind   string // what it is about, for its tag
	Title  string
	Full   string // the title with its namespace, for the tooltip
	Detail string // where it happened
	URL    string // the page about it; empty when there is none
}

func deliveryRows(list []store.Notification) []deliveryRow {
	rows := make([]deliveryRow, len(list))
	for i, n := range list {
		rows[i] = newDeliveryRow(n)
	}
	return rows
}

// newDeliveryRow words a delivery from the message that was sent. Without a
// readable one it falls back to the subject.
func newDeliveryRow(n store.Notification) deliveryRow {
	row := deliveryRow{Notification: n, Kind: triggerLabel(n.Trigger), Title: strings.TrimPrefix(n.Subject, "[Faultbox] ")}
	row.Full = row.Title
	if n.IssueID > 0 {
		row.URL = "/issues/" + strconv.FormatInt(n.IssueID, 10)
	}
	var m notify.Message
	if json.Unmarshal([]byte(n.Payload), &m) != nil {
		return row
	}
	switch {
	case m.Outgoing != nil:
		row.Kind, row.URL = "host", outgoingPath+"/"+url.PathEscape(m.Outgoing.Host)
	case m.Octane != nil:
		row.Kind, row.URL = "Octane", octanePath
	case m.Queue != nil:
		row.Kind, row.URL = "queue", "/jobs?view=queues"
	case m.Workers != nil:
		row.Kind, row.URL = "queue", "/jobs?view=workers"
	case m.RedisMemory != nil:
		row.Kind, row.URL = "Redis", "/redis"
	case m.Postgres != nil:
		row.Kind, row.URL = "PostgreSQL", postgresPath
	case m.Typesense != nil:
		row.Kind, row.URL = "Typesense", typesensePath
	case m.Issue != nil && m.Title != "":
		var where []string
		if t := m.Threshold; t != nil {
			where = append(where, fmt.Sprintf("%d times in %d min", t.Count, t.WindowMinutes))
		}
		if m.Project != nil && m.Project.Name != "" {
			where = append(where, m.Project.Name)
		}
		if m.Environment != "" {
			where = append(where, m.Environment)
		}
		row.Title, row.Full, row.Detail = classShort(m.Title), m.Title, strings.Join(where, " · ")
	}
	return row
}

// classShort is a PHP class name without its namespace.
func classShort(class string) string {
	return class[strings.LastIndex(class, `\`)+1:]
}

func triggerLabel(trigger string) string {
	switch trigger {
	case store.TriggerNewIssue:
		return "new issue"
	case store.TriggerRegression:
		return "regression"
	case store.TriggerQueueFailure:
		return "failed job"
	case store.TriggerThreshold:
		return "threshold"
	case store.TriggerTest:
		return "test"
	}
	return trigger
}

// deliveryDue reports whether a listed delivery is about to be attempted, so
// the page should look again in a moment.
func deliveryDue(rows []store.Notification, now time.Time) bool {
	return slices.ContainsFunc(rows, func(n store.Notification) bool {
		return n.Status == store.NotificationPending && !n.NextAttemptAt.After(now)
	})
}

func notificationFlash(done string) string {
	switch done {
	case "saved":
		return "Channel saved."
	case "created":
		return "Channel saved. Send a test to check that it delivers."
	case "saved-test":
		return "Channel saved and a test queued. Its result appears on this page."
	case "deleted":
		return "Channel deleted."
	case "test":
		return "Test notification queued. Its result appears on this page."
	case "retry":
		return "Delivery queued again."
	case "on":
		return "Channel turned on."
	case "off":
		return "Channel turned off. It won't send alerts until you turn it back on."
	}
	return ""
}

// ---- create and edit ----

func (h *Handler) renderChannelForm(w http.ResponseWriter, r *http.Request, status int, form channelForm) {
	_, projects, err := h.projectNames(r)
	if err != nil {
		h.serverError(w, err)
		return
	}
	title := "New " + form.Kind + " channel"
	data := map[string]any{"Form": form, "Projects": projects, "P95Limits": store.OutgoingP95Limits}
	if form.ID > 0 {
		title = form.Name
		history, err := h.store.ListNotifications(r.Context(), store.NotificationFilter{ChannelID: form.ID, Limit: channelHistoryLimit + 1})
		if err != nil {
			h.serverError(w, err)
			return
		}
		activity, err := h.store.NotificationActivity(r.Context(), form.ID, alertDays)
		if err != nil {
			h.serverError(w, err)
			return
		}
		data["More"] = len(history) > channelHistoryLimit
		data["History"] = deliveryRows(history[:min(len(history), channelHistoryLimit)])
		data["Waiting"] = deliveryDue(history, time.Now())
		data["Days"], data["Activity"], data["Chart"] = alertDays, activity, newDeliveriesChart(activity.Days)
	}
	pg := h.newPage(r, title, "notifications", data)
	pg.Flash = notificationFlash(r.URL.Query().Get("done"))
	h.render(w, status, "notification_channel", "", pg)
}

func (h *Handler) channelNew(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	if kind != store.ChannelEmail && kind != store.ChannelWebhook {
		kind = store.ChannelWebhook
	}
	form := newChannelForm(kind)
	if kind == store.ChannelEmail && r.URL.Query().Get("provider") == store.ProviderResend {
		form.Provider = store.ProviderResend
	}
	h.renderChannelForm(w, r, http.StatusOK, form)
}

func (h *Handler) channelCreate(w http.ResponseWriter, r *http.Request) {
	kind := r.PostFormValue("kind")
	if kind != store.ChannelEmail && kind != store.ChannelWebhook {
		h.errorPage(w, r, http.StatusBadRequest, "Unknown channel type.")
		return
	}
	form := parseChannelForm(r, kind)
	c, err := form.channel()
	// Email: the SMTP password, if any, or the Resend API key. Webhook: a
	// generated signing secret, shown once after creation.
	var plain string
	if err == nil && kind == store.ChannelEmail {
		plain, _, err = form.emailSecret(r)
	}
	if msg, ok := validationMessage(err); ok {
		form.Error = msg
		h.renderChannelForm(w, r, http.StatusUnprocessableEntity, form)
		return
	}
	if err != nil {
		h.serverError(w, err)
		return
	}

	if kind == store.ChannelWebhook {
		if plain, err = notify.NewWebhookSecret(); err != nil {
			h.serverError(w, err)
			return
		}
	}
	if plain != "" {
		if c.Secret, err = auth.Seal(h.opts.EncryptionKey, []byte(plain)); err != nil {
			h.serverError(w, err)
			return
		}
	}
	id, err := h.store.CreateChannel(r.Context(), c)
	if err != nil {
		h.serverError(w, err)
		return
	}
	h.notifier().InvalidateChannels()
	h.logger.Info("notification channel created", "channel_id", id, "kind", kind, "user_id", h.userID(r))
	h.audit(r, "channel_created", c.Name, kind)
	if kind == store.ChannelWebhook {
		c.ID = id
		h.renderSecret(w, r, c, plain, true)
		return
	}
	h.channelSaved(w, r, id, "created")
}

// channelSaved returns to the channel's page, after queuing a test when the
// form was sent with "Save and send test".
func (h *Handler) channelSaved(w http.ResponseWriter, r *http.Request, id int64, done string) {
	if r.PostFormValue("then") == "test" {
		if _, err := h.notifier().SendTest(r.Context(), id); err != nil {
			h.serverError(w, err)
			return
		}
		done = "saved-test"
	}
	http.Redirect(w, r, "/notifications/channels/"+strconv.FormatInt(id, 10)+"?done="+done, http.StatusSeeOther)
}

func (h *Handler) renderSecret(w http.ResponseWriter, r *http.Request, c store.Channel, secret string, created bool) {
	h.render(w, http.StatusOK, "notification_secret", "", h.newPage(r, c.Name, "notifications", map[string]any{
		"Channel": c, "Secret": secret, "Created": created,
		"SignatureHeader": notify.SignatureHeader, "TimestampHeader": notify.TimestampHeader,
	}))
}

func (h *Handler) loadChannel(w http.ResponseWriter, r *http.Request) (store.Channel, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		h.notFound(w, r)
		return store.Channel{}, false
	}
	c, err := h.store.Channel(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		h.notFound(w, r)
		return store.Channel{}, false
	}
	if err != nil {
		h.serverError(w, err)
		return store.Channel{}, false
	}
	return c, true
}

func (h *Handler) channelShow(w http.ResponseWriter, r *http.Request) {
	c, ok := h.loadChannel(w, r)
	if !ok {
		return
	}
	h.renderChannelForm(w, r, http.StatusOK, formFromChannel(c))
}

func (h *Handler) channelUpdate(w http.ResponseWriter, r *http.Request) {
	old, ok := h.loadChannel(w, r)
	if !ok {
		return
	}
	form := parseChannelForm(r, old.Kind)
	form.ID, form.SecretOf = old.ID, secretOf(old)
	c, err := form.channel()
	// A blank password or key keeps the stored one, unless the provider changed.
	var (
		plain   string
		replace bool
	)
	if err == nil && old.Kind == store.ChannelEmail {
		plain, replace, err = form.emailSecret(r)
	}
	if msg, ok := validationMessage(err); ok {
		form.Error = msg
		h.renderChannelForm(w, r, http.StatusUnprocessableEntity, form)
		return
	}
	if err != nil {
		h.serverError(w, err)
		return
	}
	if plain != "" {
		if c.Secret, err = auth.Seal(h.opts.EncryptionKey, []byte(plain)); err != nil {
			h.serverError(w, err)
			return
		}
	}
	if err := h.store.UpdateChannel(r.Context(), c, replace); err != nil {
		h.serverError(w, err)
		return
	}
	h.notifier().InvalidateChannels()
	h.audit(r, "channel_updated", c.Name, "")
	h.channelSaved(w, r, c.ID, "saved")
}

func (h *Handler) channelSetEnabled(w http.ResponseWriter, r *http.Request) {
	c, ok := h.loadChannel(w, r)
	if !ok {
		return
	}
	on := r.PostFormValue("enabled") == "1"
	if err := h.store.SetChannelEnabled(r.Context(), c.ID, on); err != nil {
		h.serverError(w, err)
		return
	}
	h.notifier().InvalidateChannels()
	done, action := "off", "channel_disabled"
	if on {
		done, action = "on", "channel_enabled"
	}
	h.audit(r, action, c.Name, "")
	http.Redirect(w, r, "/notifications?done="+done, http.StatusSeeOther)
}

func (h *Handler) channelDelete(w http.ResponseWriter, r *http.Request) {
	c, ok := h.loadChannel(w, r)
	if !ok {
		return
	}
	if err := h.store.DeleteChannel(r.Context(), c.ID); err != nil {
		h.serverError(w, err)
		return
	}
	h.notifier().InvalidateChannels()
	h.logger.Info("notification channel deleted", "channel_id", c.ID, "user_id", h.userID(r))
	h.audit(r, "channel_deleted", c.Name, "")
	http.Redirect(w, r, "/notifications?done=deleted", http.StatusSeeOther)
}

func (h *Handler) channelTest(w http.ResponseWriter, r *http.Request) {
	c, ok := h.loadChannel(w, r)
	if !ok {
		return
	}
	if _, err := h.notifier().SendTest(r.Context(), c.ID); err != nil {
		h.serverError(w, err)
		return
	}
	http.Redirect(w, r, "/notifications/channels/"+strconv.FormatInt(c.ID, 10)+"?done=test", http.StatusSeeOther)
}

func (h *Handler) channelRotateSecret(w http.ResponseWriter, r *http.Request) {
	c, ok := h.loadChannel(w, r)
	if !ok {
		return
	}
	if c.Kind != store.ChannelWebhook {
		h.errorPage(w, r, http.StatusBadRequest, "Only webhook channels have a signing secret.")
		return
	}
	secret, err := notify.NewWebhookSecret()
	if err != nil {
		h.serverError(w, err)
		return
	}
	if c.Secret, err = auth.Seal(h.opts.EncryptionKey, []byte(secret)); err != nil {
		h.serverError(w, err)
		return
	}
	if err := h.store.UpdateChannel(r.Context(), c, true); err != nil {
		h.serverError(w, err)
		return
	}
	h.logger.Info("webhook secret rotated", "channel_id", c.ID, "user_id", h.userID(r))
	h.audit(r, "channel_secret", c.Name, "")
	h.renderSecret(w, r, c, secret, false)
}

func (h *Handler) notificationRetry(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		h.notFound(w, r)
		return
	}
	if err := h.notifier().Retry(r.Context(), id); errors.Is(err, store.ErrNotFound) {
		h.errorPage(w, r, http.StatusConflict, "Only failed deliveries can be retried.")
		return
	} else if err != nil {
		h.serverError(w, err)
		return
	}
	// Back to the page the button was on.
	to := "/notifications"
	if channel, err := strconv.ParseInt(r.PostFormValue("channel"), 10, 64); err == nil && channel > 0 {
		to += "/channels/" + strconv.FormatInt(channel, 10)
	}
	http.Redirect(w, r, to+"?done=retry", http.StatusSeeOther)
}
