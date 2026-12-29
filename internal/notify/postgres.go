package notify

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Postgres describes an alert about a monitored PostgreSQL server. Which
// figures are set depends on the rule.
type Postgres struct {
	Server    string `json:"server"`
	Rule      string `json:"rule"` // unreachable, connections, stuck or blocked
	Recovered bool   `json:"recovered"`
	Reason    string `json:"reason,omitempty"` // why it can't be checked

	Connections    int64 `json:"connections,omitempty"`
	MaxConnections int64 `json:"max_connections,omitempty"`
	Percent        int64 `json:"percent,omitempty"`
	Threshold      int64 `json:"threshold,omitempty"`

	DurationMs   int64            `json:"duration_ms,omitempty"`
	LimitMinutes int              `json:"limit_minutes,omitempty"`
	Session      *PostgresSession `json:"session,omitempty"`
	BlockedBy    *PostgresSession `json:"blocked_by,omitempty"`

	URL string `json:"url,omitempty"`
}

// PostgresSession is a session an alert is about. Values in its query are masked.
type PostgresSession struct {
	PID         int64  `json:"pid"`
	Database    string `json:"database"`
	User        string `json:"user"`
	Application string `json:"application"`
	State       string `json:"state"`
	Query       string `json:"query"`
}

// PostgresAlert records and queues an alert about a server for every enabled
// channel. The PostgreSQL collector decides when.
func (n *Notifier) PostgresAlert(ctx context.Context, targetID int64, p Postgres) error {
	p.URL = n.serverURL("postgres", targetID)
	return n.serverAlert(ctx, "PostgreSQL", func(channel string) Message { return postgresMessage(channel, p) })
}

// serverURL links to a monitored server's page, or is "" when Faultbox doesn't
// know its own address.
func (n *Notifier) serverURL(page string, targetID int64) string {
	if n.opts.PublicURL == "" {
		return ""
	}
	return strings.TrimRight(n.opts.PublicURL, "/") + "/" + page + "/" + strconv.FormatInt(targetID, 10)
}

// serverAlert records and queues a message about a monitored server for every
// enabled channel.
func (n *Notifier) serverAlert(ctx context.Context, what string, message func(channel string) Message) error {
	channels, err := n.store.Channels(ctx)
	if err != nil {
		return fmt.Errorf("load channels for %s alert: %w", what, err)
	}
	for _, c := range channels {
		if !c.Enabled {
			continue
		}
		msg := message(c.Name)
		payload, err := msg.encode()
		if err != nil {
			return fmt.Errorf("encode %s alert: %w", what, err)
		}
		id, err := n.store.InsertNotification(ctx, store.Notification{
			ChannelID: c.ID, Trigger: store.TriggerThreshold, Subject: msg.Subject, Payload: payload,
		})
		if err != nil {
			return fmt.Errorf("record %s alert for channel %d: %w", what, c.ID, err)
		}
		n.raised.Add(1)
		n.enqueue(id)
	}
	return nil
}

func postgresMessage(channel string, p Postgres) Message {
	title, detail := "", ""
	switch {
	case p.Recovered:
		title = "PostgreSQL " + p.Server + " can be checked again"
	case p.Rule == store.PostgresConnections:
		title = "PostgreSQL " + p.Server + " is running out of connections"
		if p.Percent >= 100 {
			title = "PostgreSQL " + p.Server + " has no connections left"
		}
		detail = p.usage()
	case p.Rule == store.PostgresStuck:
		title, detail = "Long transaction on PostgreSQL "+p.Server, "open for "+waitText(p.DurationMs)
	case p.Rule == store.PostgresBlocked:
		title, detail = "Blocked query on PostgreSQL "+p.Server, "waiting for "+waitText(p.DurationMs)
	default:
		title, detail = "PostgreSQL "+p.Server+" can't be checked", strings.TrimSuffix(p.Reason, ".")
	}
	subject := "[Faultbox] " + title
	if detail != "" {
		subject += ": " + detail
	}
	return Message{Trigger: store.TriggerThreshold, Title: oneLine(title, 120), Channel: channel, Postgres: &p, Subject: oneLine(subject, 200)}
}

// usage is "" when the server was full before its limit was ever read.
func (p Postgres) usage() string {
	if p.MaxConnections <= 0 {
		return ""
	}
	return fmt.Sprintf("%d of %d in use (%d%%)", p.Connections, p.MaxConnections, p.Percent)
}

// text renders the body of the alert's email, up to the signature.
func (p Postgres) text() string {
	var b strings.Builder
	switch {
	case p.Recovered:
		fmt.Fprintf(&b, "Faultbox can check the PostgreSQL server %s again.\n", p.Server)
	case p.Rule == store.PostgresConnections:
		if p.Percent >= 100 {
			fmt.Fprintf(&b, "Every connection of the PostgreSQL server %s is in use. New ones are refused.\n\n", p.Server)
		} else {
			fmt.Fprintf(&b, "The PostgreSQL server %s is running out of connections.\n\n", p.Server)
		}
		if usage := p.usage(); usage != "" {
			b.WriteString("Connections: " + usage + "\n")
		}
		fmt.Fprintf(&b, "Alert from:  %d%%\n", p.Threshold)
		b.WriteString("\nThe server's page shows which users and applications hold them.\n")
	case p.Rule == store.PostgresStuck:
		fmt.Fprintf(&b, "A transaction on the PostgreSQL server %s has been open for %s.\n\n", p.Server, waitText(p.DurationMs))
		p.session(&b)
		b.WriteString("\nWhile it's open it can hold locks, and VACUUM can't clean up behind it.\n")
	case p.Rule == store.PostgresBlocked:
		fmt.Fprintf(&b, "A query on the PostgreSQL server %s has waited %s for a lock.\n\n", p.Server, waitText(p.DurationMs))
		p.session(&b)
		if s := p.BlockedBy; s != nil {
			b.WriteString("\nIt waits for:\n\n")
			s.text(&b)
		}
	default:
		fmt.Fprintf(&b, "Faultbox can't check the PostgreSQL server %s.\n\nReason: %s\n", p.Server, p.Reason)
	}
	if p.URL != "" {
		b.WriteString("\nOpen in Faultbox: " + p.URL + "\n")
	}
	switch {
	case p.Recovered:
	case p.Rule == store.PostgresUnreachable:
		b.WriteString("\nThis is sent once. You'll hear when it works again.\n")
	default:
		b.WriteString("\nThis is sent once. You'll hear about it again if it gets worse, or comes back after 15 minutes without the problem.\n")
	}
	return b.String()
}

func (p Postgres) session(b *strings.Builder) {
	if p.Session != nil {
		p.Session.text(b)
	}
	fmt.Fprintf(b, "Limit:       %s\n", plural(p.LimitMinutes, "minute"))
}

func (s PostgresSession) text(b *strings.Builder) {
	for _, line := range [][2]string{
		{"Database:    ", s.Database}, {"User:        ", s.User}, {"Application: ", s.Application}, {"State:       ", s.State}, {"Query:       ", s.Query},
	} {
		if line[1] != "" {
			b.WriteString(line[0] + oneLine(line[1], 500) + "\n")
		}
	}
	fmt.Fprintf(b, "Process ID:  %d\n", s.PID)
}
