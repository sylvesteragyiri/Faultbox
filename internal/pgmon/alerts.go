package pgmon

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/monitor"
	"github.com/sylvesteragyiri/faultbox/internal/notify"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// UnreachableAfter is how many checks in a row must fail.
const UnreachableAfter = 3

// Thresholds are the percentages of max_connections that raise an alert.
var Thresholds = []int64{80, 90, 100}

// finding comes with the alert to send if it's news. A rule a check can't
// judge has none.
type finding struct {
	monitor.Finding
	alert notify.Postgres
}

func found(rule string) finding {
	return finding{Finding: monitor.Finding{Rule: rule, Recovers: rule == store.PostgresUnreachable}}
}

func reachable(t store.PostgresTarget, r Reading) []finding {
	return []finding{
		found(store.PostgresUnreachable),
		connectionsFinding(r.State.Connections, r.State.MaxConnections, r.State.Percent()),
		stuckFinding(t, r.sessions),
		blockedFinding(t, r.sessions),
	}
}

func full(limit int64) []finding {
	return []finding{found(store.PostgresUnreachable), connectionsFinding(limit, limit, 100)}
}

func unreachable(failures int, reason string) []finding {
	if failures < UnreachableAfter {
		return nil
	}
	f := found(store.PostgresUnreachable)
	f.Level, f.alert.Reason = 1, reason
	return []finding{f}
}

func connectionsFinding(used, limit, percent int64) finding {
	f := found(store.PostgresConnections)
	for _, threshold := range Thresholds {
		if percent >= threshold {
			f.Level = threshold
		}
	}
	f.alert = notify.Postgres{Connections: used, MaxConnections: limit, Percent: percent, Threshold: f.Level}
	return f
}

// stuckFinding looks at the oldest open transaction. Every query runs in one,
// so this covers long queries too.
func stuckFinding(t store.PostgresTarget, sessions []store.PostgresSession) finding {
	f := found(store.PostgresStuck)
	f.Off = t.StuckMinutes <= 0
	var worst *store.PostgresSession
	for i, s := range sessions {
		if !ignored(t.IgnoreApps, s.Application) && (worst == nil || s.TransactionMs > worst.TransactionMs) {
			worst = &sessions[i]
		}
	}
	if worst != nil && worst.TransactionMs >= minutesMs(t.StuckMinutes) {
		f.Level, f.alert = 1, aboutSession(*worst, worst.TransactionMs, t.StuckMinutes)
	}
	return f
}

func blockedFinding(t store.PostgresTarget, sessions []store.PostgresSession) finding {
	f := found(store.PostgresBlocked)
	f.Off = t.BlockedMinutes <= 0
	var worst *store.PostgresSession
	for i, s := range sessions {
		if s.Waiting && (worst == nil || s.WaitingMs > worst.WaitingMs) {
			worst = &sessions[i]
		}
	}
	if worst == nil || worst.WaitingMs < minutesMs(t.BlockedMinutes) {
		return f
	}
	f.Level, f.alert = 1, aboutSession(*worst, worst.WaitingMs, t.BlockedMinutes)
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
		alerts := monitor.Alerts{
			Known: known,
			Send: func(recovered bool) error {
				f.alert.Server, f.alert.Rule, f.alert.Recovered = t.Name, f.Rule, recovered
				return c.alerts.PostgresAlert(ctx, t.ID, f.alert)
			},
			Save:   func(a store.ServerAlert) error { return c.store.SavePostgresAlert(ctx, t.ID, a) },
			Forget: func(rule string) error { return c.store.DeletePostgresAlert(ctx, t.ID, rule) },
		}
		if err := alerts.Settle(f.Finding, now); err != nil {
			return err
		}
	}
	return nil
}
