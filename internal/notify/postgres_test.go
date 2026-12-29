package notify

import (
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestPostgresAlertText(t *testing.T) {
	t.Parallel()
	waiting := &PostgresSession{PID: 41, Database: "shop", User: "app", Application: "horizon", State: "active", Query: "UPDATE users SET email = ?"}
	holder := &PostgresSession{PID: 40, Database: "shop", User: "admin", State: "idle in transaction", Query: "LOCK TABLE users"}
	for name, tt := range map[string]struct {
		p       Postgres
		subject string
		want    []string
		not     string
	}{
		"unreachable": {Postgres{Rule: store.PostgresUnreachable, Reason: "PostgreSQL did not respond in time."},
			"[Faultbox] PostgreSQL Main can't be checked: PostgreSQL did not respond in time",
			[]string{"Reason: PostgreSQL did not respond in time.", "when it works again", "Open in Faultbox: https://x/postgres/1", `"Ops" channel`}, "Limit:"},
		"recovered": {Postgres{Rule: store.PostgresUnreachable, Recovered: true},
			"[Faultbox] PostgreSQL Main can be checked again", []string{"can check the PostgreSQL server Main again"}, "sent once"},
		"connections": {Postgres{Rule: store.PostgresConnections, Connections: 82, MaxConnections: 100, Percent: 82, Threshold: 80},
			"[Faultbox] PostgreSQL Main is running out of connections: 82 of 100 in use (82%)", []string{"Connections: 82 of 100", "Alert from:  80%"}, "refused"},
		"full, limit unknown": {Postgres{Rule: store.PostgresConnections, Percent: 100, Threshold: 100},
			"[Faultbox] PostgreSQL Main has no connections left", []string{"New ones are refused"}, "0 of 0"},
		"stuck": {Postgres{Rule: store.PostgresStuck, DurationMs: 372_000, LimitMinutes: 5, Session: holder},
			"[Faultbox] Long transaction on PostgreSQL Main: open for 6 min",
			[]string{"open for 6 min", "Database:    shop", "State:       idle in transaction", "Limit:       5 minutes"}, "Application:"},
		"blocked": {Postgres{Rule: store.PostgresBlocked, DurationMs: 61_000, LimitMinutes: 1, Session: waiting, BlockedBy: holder},
			"[Faultbox] Blocked query on PostgreSQL Main: waiting for 1 min",
			[]string{"UPDATE users SET email = ?", "It waits for:", "LOCK TABLE users", "Process ID:  40", "Limit:       1 minute\n"}, ""},
	} {
		tt.p.Server, tt.p.URL = "Main", "https://x/postgres/1"
		m := postgresMessage("Ops", tt.p)
		if m.Subject != tt.subject {
			t.Errorf("%s: subject %q", name, m.Subject)
		}
		text := m.text()
		for _, want := range tt.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s: missing %q in\n%s", name, want, text)
			}
		}
		if tt.not != "" && strings.Contains(text, tt.not) {
			t.Errorf("%s: has %q in\n%s", name, tt.not, text)
		}
	}
}
