package notify

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Message is an alert as rendered when it was raised. It is stored as the
// history row's payload, sent as the webhook body, and turned into the
// email text.
type Message struct {
	DeliveryID  int64        `json:"delivery_id"` // set when sent
	Trigger     string       `json:"trigger"`
	Title       string       `json:"title"`
	Subject     string       `json:"subject"`
	Channel     string       `json:"channel"`
	Project     *ProjectRef  `json:"project,omitempty"`
	Environment string       `json:"environment,omitempty"`
	Issue       *IssueRef    `json:"issue,omitempty"`
	Threshold   *ThresholdOf `json:"threshold,omitempty"`
	RedisMemory *RedisMemory `json:"redis_memory,omitempty"`
	Outgoing    *Outgoing    `json:"outgoing,omitempty"`
	Octane      *Octane      `json:"octane,omitempty"`
	Queue       *Queue       `json:"queue,omitempty"`
	Workers     *Workers     `json:"workers,omitempty"`
	Postgres    *Postgres    `json:"postgres,omitempty"`
	Typesense   *Typesense   `json:"typesense,omitempty"`
	SentAt      time.Time    `json:"sent_at"` // set when sent

	raisedAt time.Time // set when sent
}

// RedisMemory describes a Redis memory threshold crossing.
type RedisMemory struct {
	Server    string `json:"server"`
	UsedBytes int64  `json:"used_bytes"`
	MaxBytes  int64  `json:"max_bytes"`
	Percent   int64  `json:"percent"`
	Threshold int64  `json:"threshold"`
}

// Outgoing describes a host the app calls that failed too often or was too
// slow over one 5-minute period.
type Outgoing struct {
	Host             string    `json:"host"`
	Rule             string    `json:"rule"` // failures or slow
	Calls            int64     `json:"calls"`
	Failed           int64     `json:"failed"`
	ServerErrors     int64     `json:"server_errors"`
	TimedOut         int64     `json:"timed_out"`
	ConnectionFailed int64     `json:"connection_failed"`
	FailurePercent   float64   `json:"failure_percent"`
	P95Ms            int64     `json:"p95_ms"` // approximate
	MaxMs            int64     `json:"max_ms"`
	LimitPercent     int       `json:"limit_percent,omitempty"`
	LimitMs          int64     `json:"limit_ms,omitempty"`
	From             time.Time `json:"from"`
	To               time.Time `json:"to"`
	URL              string    `json:"url,omitempty"`
}

// ProjectRef names the project an alert is about.
type ProjectRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// IssueRef summarises the issue an alert is about.
type IssueRef struct {
	ID              int64     `json:"id"`
	Title           string    `json:"title"`
	Category        string    `json:"category"`
	ExceptionType   string    `json:"exception_type"`
	Message         string    `json:"message"`
	Culprit         string    `json:"culprit,omitempty"`
	JobName         string    `json:"job_name,omitempty"`
	Status          string    `json:"status"`
	OccurrenceCount int64     `json:"occurrence_count"`
	FirstSeenAt     time.Time `json:"first_seen_at"`
	LastSeenAt      time.Time `json:"last_seen_at"`
	URL             string    `json:"url,omitempty"`
}

// ThresholdOf explains a threshold alert.
type ThresholdOf struct {
	Count         int64 `json:"count"`
	Limit         int   `json:"limit"`
	WindowMinutes int   `json:"window_minutes"`
}

func (m Message) encode() (string, error) {
	b, err := json.Marshal(m)
	return string(b), err
}

func decodeMessage(payload string) (Message, error) {
	var m Message
	err := json.Unmarshal([]byte(payload), &m)
	return m, err
}

// oneLine keeps user-controlled text (exception messages, job names) from
// breaking email headers or flooding subjects.
func oneLine(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > limit {
		return string(r[:limit-1]) + "…"
	}
	return s
}

func issueURL(publicURL string, id int64) string {
	if publicURL == "" {
		return ""
	}
	return strings.TrimRight(publicURL, "/") + "/issues/" + strconv.FormatInt(id, 10)
}

func windowText(minutes int) string {
	switch {
	case minutes%1440 == 0:
		return plural(minutes/1440, "day")
	case minutes%60 == 0:
		return plural(minutes/60, "hour")
	}
	return plural(minutes, "minute")
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return strconv.Itoa(n) + " " + unit + "s"
}

func buildMessage(trigger string, c store.Channel, is store.Issue, project, env string, count int64, publicURL string) Message {
	title := is.ExceptionType
	if is.JobName != "" {
		title = is.JobName
	}
	title = oneLine(title, 120)
	m := Message{
		Trigger: trigger, Title: title, Channel: c.Name, Environment: env,
		Project: &ProjectRef{ID: is.ProjectID, Name: project},
		Issue: &IssueRef{
			ID: is.ID, Title: title, Category: is.Category, ExceptionType: is.ExceptionType,
			Message: oneLine(is.Message, 500), Culprit: is.Culprit, JobName: is.JobName, Status: is.Status,
			OccurrenceCount: is.OccurrenceCount, FirstSeenAt: is.FirstSeenAt.UTC(), LastSeenAt: is.LastSeenAt.UTC(),
			URL: issueURL(publicURL, is.ID),
		},
	}
	where := project
	if env != "" {
		where += " (" + env + ")"
	}
	switch trigger {
	case store.TriggerNewIssue:
		m.Subject = "New issue in " + where + ": " + title
	case store.TriggerRegression:
		m.Subject = "Regression in " + where + ": " + title
	case store.TriggerQueueFailure:
		m.Subject = "Job failed in " + where + ": " + title
	case store.TriggerThreshold:
		m.Threshold = &ThresholdOf{Count: count, Limit: c.ThresholdCount, WindowMinutes: c.ThresholdWindow}
		m.Subject = fmt.Sprintf("%s happened %d times in %s in %s", title, count, windowText(c.ThresholdWindow), where)
	}
	m.Subject = oneLine("[Faultbox] "+m.Subject, 200)
	return m
}

func outgoingMessage(c store.Channel, rule store.OutgoingRule, p store.OutgoingPeriodStat, project string, from time.Time, publicURL string) Message {
	o := &Outgoing{
		Host: p.Host, Rule: string(rule), Calls: p.Calls, Failed: p.Failures(),
		ServerErrors: p.ServerError, TimedOut: p.TimedOut, ConnectionFailed: p.ConnectionFailed,
		FailurePercent: p.FailurePercent(), P95Ms: p.P95Ms(), MaxMs: p.MaxMs,
		From: from.UTC(), To: from.Add(store.OutgoingPeriod).UTC(),
	}
	if publicURL != "" {
		o.URL = strings.TrimRight(publicURL, "/") + "/outgoing/" + url.PathEscape(p.Host) + "?range=1h"
	}
	where := project + " (" + p.Environment + ")"
	var title, detail string
	if rule == store.OutgoingRuleSlow {
		o.LimitMs = c.OutgoingP95Ms
		title = p.Host + " is slow"
		detail = "p95 over " + msText(o.LimitMs)
	} else {
		o.LimitPercent = c.OutgoingFailurePercent
		title = p.Host + " is failing"
		detail = fmt.Sprintf("%g%% of %s", o.FailurePercent, plural(int(p.Calls), "call"))
	}
	return Message{
		Trigger: store.TriggerThreshold, Title: oneLine(title, 120), Channel: c.Name, Environment: p.Environment,
		Project: &ProjectRef{ID: p.ProjectID, Name: project}, Outgoing: o,
		Subject: oneLine("[Faultbox] "+title+" in "+where+": "+detail, 200),
	}
}

// text renders the body of a host alert's email, up to the signature.
func (o Outgoing) text(where string) string {
	var b strings.Builder
	if o.LimitMs > 0 {
		fmt.Fprintf(&b, "Calls to %s are slow in %s.\n\n", o.Host, where)
		fmt.Fprintf(&b, "p95:           about %s (alert over %s)\n", msText(o.P95Ms), msText(o.LimitMs))
		fmt.Fprintf(&b, "Slowest:       %s\n", msText(o.MaxMs))
		fmt.Fprintf(&b, "Calls:         %d, of which %d failed\n", o.Calls, o.Failed)
	} else {
		fmt.Fprintf(&b, "Calls to %s are failing in %s.\n\n", o.Host, where)
		fmt.Fprintf(&b, "Failed:        %d of %d calls, %g%% (alert from %d%%)\n", o.Failed, o.Calls, o.FailurePercent, o.LimitPercent)
		fmt.Fprintf(&b, "Server errors: %d\n", o.ServerErrors)
		fmt.Fprintf(&b, "Timed out:     %d\n", o.TimedOut)
		fmt.Fprintf(&b, "No connection: %d\n", o.ConnectionFailed)
	}
	fmt.Fprintf(&b, "Period:        %s to %s\n", o.From.Format("2006-01-02 15:04"), o.To.Format("15:04 UTC"))
	if o.URL != "" {
		b.WriteString("\nOpen in Faultbox: " + o.URL + "\n")
	}
	b.WriteString("\nThis is sent once. You'll hear about this host again if it recovers and then goes over the limit again.\n")
	return b.String()
}

func msText(ms int64) string {
	if ms < 1000 {
		return strconv.FormatInt(ms, 10) + " ms"
	}
	return strconv.FormatFloat(math.Round(float64(ms)/100)/10, 'f', -1, 64) + " s"
}

func testMessage(c store.Channel) Message {
	return Message{
		Trigger: store.TriggerTest, Title: "Test notification", Channel: c.Name,
		Subject: oneLine("[Faultbox] Test notification for "+c.Name, 200),
	}
}

var triggerHeadline = map[string]string{
	store.TriggerNewIssue:     "A new issue was detected",
	store.TriggerRegression:   "A resolved issue happened again",
	store.TriggerQueueFailure: "A queued job failed and won't be retried",
	store.TriggerThreshold:    "An issue passed its occurrence threshold",
	store.TriggerTest:         "This is a test notification",
}

// text renders the plain-text email body.
func (m Message) text() string {
	if m.RedisMemory != nil {
		return fmt.Sprintf("Redis server %q is using %d%% of its configured maxmemory (%s of %s). It crossed the %d%% alert threshold.\n\n--\nSent by the %q channel in Faultbox.\n",
			m.RedisMemory.Server, m.RedisMemory.Percent, byteText(m.RedisMemory.UsedBytes), byteText(m.RedisMemory.MaxBytes), m.RedisMemory.Threshold, m.Channel)
	}
	if m.Postgres != nil {
		return m.Postgres.text() + "\n--\nSent by the \"" + m.Channel + "\" channel in Faultbox.\n"
	}
	if m.Typesense != nil {
		return m.Typesense.text() + "\n--\nSent by the \"" + m.Channel + "\" channel in Faultbox.\n"
	}
	if m.Outgoing != nil || m.Octane != nil || m.Queue != nil || m.Workers != nil {
		where := m.Environment
		if m.Project != nil {
			where = m.Project.Name + " (" + m.Environment + ")"
		}
		body := ""
		switch {
		case m.Outgoing != nil:
			body = m.Outgoing.text(where)
		case m.Octane != nil:
			body = m.Octane.text(where)
		case m.Workers != nil:
			body = m.Workers.text(where)
		default:
			body = m.Queue.text(where)
		}
		return body + "\n--\nSent by the \"" + m.Channel + "\" channel in Faultbox.\n"
	}
	var b strings.Builder
	b.WriteString(triggerHeadline[m.Trigger])
	if m.Project != nil && m.Project.Name != "" {
		b.WriteString(" in " + m.Project.Name)
		if m.Environment != "" {
			b.WriteString(" (" + m.Environment + ")")
		}
	}
	b.WriteString(".\n\n")
	if is := m.Issue; is != nil {
		b.WriteString(is.Title + "\n")
		if is.JobName != "" {
			b.WriteString(is.ExceptionType + "\n")
		}
		b.WriteString(is.Message + "\n\n")
		if m.Threshold != nil {
			fmt.Fprintf(&b, "Occurrences: %d in the last %s (threshold %d)\n",
				m.Threshold.Count, windowText(m.Threshold.WindowMinutes), m.Threshold.Limit)
		}
		if is.Culprit != "" {
			b.WriteString("Where:       " + is.Culprit + "\n")
		}
		fmt.Fprintf(&b, "Events:      %d\n", is.OccurrenceCount)
		b.WriteString("First seen:  " + is.FirstSeenAt.Format("2006-01-02 15:04 UTC") + "\n")
		b.WriteString("Last seen:   " + is.LastSeenAt.Format("2006-01-02 15:04 UTC") + "\n")
		b.WriteString("Status:      " + is.Status + "\n")
		if is.URL != "" {
			b.WriteString("\nOpen in Faultbox: " + is.URL + "\n")
		}
	} else {
		b.WriteString("If you can read this, the channel is set up correctly.\n")
	}
	b.WriteString("\n--\nSent by the \"" + m.Channel + "\" channel in Faultbox.\n")
	return b.String()
}

func byteText(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 6; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
