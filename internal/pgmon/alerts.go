package pgmon

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/notify"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

const (
	// UnreachableAfter is how many checks in a row must fail.
	UnreachableAfter = 3
	// rearmAfter is how long a problem must be gone to be news again.
	rearmAfter = 15 * time.Minute
)

// Thresholds are the percentages of max_connections that raise an alert.
var Thresholds = []int64{80, 90, 100}

// finding is what a check says about one rule: how bad it is, 0 when all is
// well, and the alert to send if it's news. A rule a check can't judge has none.
type finding struct {
	rule  string
	level int64
	off   bool // the rule is turned off
	alert notify.Postgres
}

func reachable(t store.PostgresTarget, r Reading) []finding {
	return []finding{
		{rule: store.PostgresUnreachable},
		connectionsFinding(r.State.Connections, r.State.MaxConnections, r.State.Percent()),
		stuckFinding(t, r.sessions),
		blockedFinding(t, r.sessions),
	}
}

func full(limit int64) []finding {
	return []finding{{rule: store.PostgresUnreachable}, connectionsFinding(limit, limit, 100)}
}

func unreachable(failures int, reason string) []finding {
	if failures < UnreachableAfter {
		return nil
	}
	return []finding{{rule: store.PostgresUnreachable, level: 1, alert: notify.Postgres{Reason: reason}}}
}

func connectionsFinding(used, limit, percent int64) finding {
	f := finding{rule: store.PostgresConnections}
	for _, threshold := range Thresholds {
		if percent >= threshold {
			f.level = threshold
		}
	}
	f.alert = notify.Postgres{Connections: used, MaxConnections: limit, Percent: percent, Threshold: f.level}
	return f
}

// stuckFinding looks at the oldest open transaction. Every query runs in one,
// so this covers long queries too.
func stuckFinding(t store.PostgresTarget, sessions []store.PostgresSession) finding {
	f := finding{rule: store.PostgresStuck, off: t.StuckMinutes <= 0}
	var worst *store.PostgresSession
	for i, s := range sessions {
		if !ignored(t.IgnoreApps, s.Application) && (worst == nil || s.TransactionMs > worst.TransactionMs) {
			worst = &sessions[i]
		}
	}
	if worst != nil && worst.TransactionMs >= minutesMs(t.StuckMinutes) {
		f.level, f.alert = 1, aboutSession(*worst, worst.TransactionMs, t.StuckMinutes)
	}
	return f
}

func blockedFinding(t store.PostgresTarget, sessions []store.PostgresSession) finding {
	f := finding{rule: store.PostgresBlocked, off: t.BlockedMinutes <= 0}
	var worst *store.PostgresSession
	for i, s := range sessions {
		if s.Waiting && (worst == nil || s.WaitingMs > worst.WaitingMs) {
			worst = &sessions[i]
		}
	}
	if worst == nil || worst.WaitingMs < minutesMs(t.BlockedMinutes) {
		return f
	}
	f.level, f.alert = 1, aboutSession(*worst, worst.WaitingMs, t.BlockedMinutes)
	for _, s := range sessions {
		if slices.Contains(worst.BlockedBy, s.PID) {
			b := notifySession(s)
			f.alert.BlockedBy = &b
			break
		}
	}
	return f
}

func aboutSession(s store.PostgresSession, ms int64, limit int) notify.Postgres {
	session := notifySession(s)
	return notify.Postgres{DurationMs: ms, LimitMinutes: limit, Session: &session}
}

func notifySession(s store.PostgresSession) notify.PostgresSession {
	return notify.PostgresSession{PID: s.PID, Database: s.Database, User: s.User, Application: s.Application, State: s.State, Query: s.Query}
}

func minutesMs(n int) int64 { return (time.Duration(n) * time.Minute).Milliseconds() }

// ignored reports whether an application is in a comma-separated list.
func ignored(list, application string) bool {
	application = strings.TrimSpace(application)
	for name := range strings.SplitSeq(list, ",") {
		if name = strings.TrimSpace(name); name != "" && strings.EqualFold(name, application) {
			return true
		}
	}
	return false
}

// alert sends what is news among the findings, and remembers it.
func (c *Collector) alert(ctx context.Context, t store.PostgresTarget, now time.Time, findings []finding) error {
	if !t.AlertEnabled || c.alerts == nil || len(findings) == 0 {
		return nil
	}
	known, err := c.store.PostgresAlerts(ctx, t.ID)
	if err != nil {
		return err
	}
	for _, f := range findings {
		var last *store.PostgresAlert
		if a, ok := known[f.rule]; ok {
			last = &a
		}
		next, what := decide(last, f, now)
		if what != silent {
			f.alert.Server, f.alert.Rule, f.alert.Recovered = t.Name, f.rule, what == sendRecovered
			if err := c.alerts.PostgresAlert(ctx, t.ID, f.alert); err != nil {
				return err
			}
		}
		switch {
		case next == nil && last != nil:
			err = c.store.DeletePostgresAlert(ctx, t.ID, f.rule)
		case next != nil && (last == nil || *next != *last):
			err = c.store.SavePostgresAlert(ctx, t.ID, *next)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type news int

const (
	silent news = iota
	send
	sendRecovered
)

// decide compares a finding with what was last alerted about, and returns
// what to remember (nil for nothing) and what to send. A problem that comes
// back within rearmAfter isn't news, unless it's worse.
func decide(last *store.PostgresAlert, f finding, now time.Time) (*store.PostgresAlert, news) {
	if f.off {
		return nil, silent
	}
	raised := &store.PostgresAlert{Rule: f.rule, Level: f.level, Active: true, AlertedAt: now}
	if last == nil {
		if f.level == 0 {
			return nil, silent
		}
		return raised, send
	}
	next := *last
	gone := !last.Active && now.Sub(last.ClearedAt) >= rearmAfter
	switch {
	case f.level == 0 && last.Active:
		next.Active, next.ClearedAt = false, now
		if f.rule == store.PostgresUnreachable {
			return &next, sendRecovered
		}
	case f.level == 0 && gone:
		return nil, silent
	case f.level == 0:
	case gone, f.level > last.Level:
		return raised, send
	case !last.Active && f.rule != store.PostgresUnreachable:
		next.Active, next.ClearedAt = true, time.Time{}
	}
	// A server that was called reachable again and isn't stays "cleared", so
	// that this is told once the time is up.
	return &next, silent
}
