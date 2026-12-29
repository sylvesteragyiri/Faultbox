package pgmon

import (
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestURLRules(t *testing.T) {
	// None of the driver's own sources of settings may matter.
	t.Setenv("PGHOST", "elsewhere")
	t.Setenv("PGSSLMODE", "disable")
	t.Setenv("PGPASSWORD", "other")
	t.Setenv("PGOPTIONS", "-c statement_timeout=0")
	cfg, err := parseURL("postgresql://faultbox:p%40ss@db.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "db.example.com" || cfg.Port != 5432 || cfg.Database != "postgres" || cfg.User != "faultbox" || cfg.Password != "p@ss" ||
		cfg.SSLMode != pq.SSLModeRequire || cfg.Options != "" || cfg.Runtime["default_transaction_read_only"] != "on" || cfg.Runtime["statement_timeout"] != "3000" {
		t.Errorf("config = %+v", cfg)
	}
	for raw, mode := range map[string]pq.SSLMode{
		"postgres://u:p@db/x?sslmode=disable": pq.SSLModeDisable, "postgres://u:p@db/x?sslmode=require": pq.SSLModeRequire,
		"postgres://u:p@[::1]:6432/x?sslmode=verify-full": pq.SSLModeVerifyFull,
	} {
		if cfg, err := parseURL(raw); err != nil || cfg.SSLMode != mode {
			t.Errorf("%s: %q, %v", raw, cfg.SSLMode, err)
		}
	}
	for name, raw := range map[string]string{ //nolint:gosec // G101: made-up passwords that must not show up in errors
		"empty": "", "scheme": "mysql://u:hunter2@db/x", "no host": "postgres://u:hunter2@/x", "opaque": "postgres:u:hunter2@db",
		"key words": "host=db user=u password=hunter2", "several hosts": "postgres://u:hunter2@a,b/x", "socket": "postgres://u:hunter2@%2Fvar%2Frun/x",
		"no user": "postgres://db/x", "no password": "postgres://hunter2@db/x", "port": "postgres://u:hunter2@db:0/x", "big port": "postgres://u:hunter2@db:70000/x",
		"fragment": "postgres://u:hunter2@db/x#y", "weak mode": "postgres://u:hunter2@db/x?sslmode=prefer", "mode twice": "postgres://u:hunter2@db/x?sslmode=require&sslmode=disable",
		"other setting": "postgres://u:hunter2@db/x?options=-csearch_path%3Dx", "certificate": "postgres://u:hunter2@db/x?sslkey=/etc/key",
		"too long": "postgres://u:hunter2@db/" + strings.Repeat("x", maxURLLen),
	} {
		if err := CheckURL(raw); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCountsBetweenChecks(t *testing.T) {
	t.Parallel()
	at := time.Unix(1_800_000_000, 0)
	last := remembered{at: at, counters: map[string]counters{
		"shop": {commits: 100, rollbacks: 5, hit: 900, read: 100, temp: 10, deadlocks: 1, reset: 7}, "reset": {commits: 50, reset: 1},
		"crashed": {commits: 50}, "dropped": {commits: 9},
	}}
	next := remembered{at: at.Add(time.Minute), counters: map[string]counters{
		"shop": {commits: 160, rollbacks: 6, hit: 1000, read: 101, temp: 40, deadlocks: 3, reset: 7}, "reset": {commits: 60, reset: 2},
		"crashed": {commits: 3}, "new": {commits: 1000},
	}}
	want := store.PostgresCounts{CoveredMs: 60_000, Commits: 60, Rollbacks: 1, BlocksHit: 100, BlocksRead: 1, TempBytes: 30, Deadlocks: 2}
	if got := countsBetween(last, next); got != want {
		t.Errorf("counts = %+v", got)
	}
	none := store.PostgresCounts{}
	if got := countsBetween(remembered{}, next); got != none {
		t.Errorf("the first check counted %+v", got)
	}
	next.at = at.Add(maxGap + time.Second)
	if got := countsBetween(last, next); got != none {
		t.Errorf("after a long gap: %+v", got)
	}
	next.at = at.Add(-time.Second)
	if got := countsBetween(last, next); got != none {
		t.Errorf("after the clock was set back: %+v", got)
	}
}

func TestStuckAndBlockedFindings(t *testing.T) {
	t.Parallel()
	target := store.PostgresTarget{StuckMinutes: 5, BlockedMinutes: 1, IgnoreApps: " PG_Dump , ,nightly"}
	sessions := []store.PostgresSession{
		{PID: 1, Application: "shop", Waiting: true, WaitingMs: 61_000, TransactionMs: 62_000, BlockedBy: []int64{3}, Query: "UPDATE a"},
		{PID: 2, Application: "pg_dump", TransactionMs: 9_000_000},
		{PID: 3, Application: "tinker", TransactionMs: 400_000, State: "idle in transaction"},
	}
	stuck := stuckFinding(target, sessions)
	if stuck.Level != 1 || stuck.alert.Session.PID != 3 || stuck.alert.DurationMs != 400_000 || stuck.alert.LimitMinutes != 5 {
		t.Errorf("stuck = %+v", stuck)
	}
	blocked := blockedFinding(target, sessions)
	if blocked.Level != 1 || blocked.alert.Session.PID != 1 || blocked.alert.BlockedBy == nil || blocked.alert.BlockedBy.PID != 3 {
		t.Errorf("blocked = %+v", blocked)
	}
	if f := stuckFinding(target, sessions[:2]); f.Level != 0 {
		t.Errorf("an ignored application is stuck: %+v", f)
	}
	target.StuckMinutes, target.BlockedMinutes = 0, 0
	if a, b := stuckFinding(target, sessions), blockedFinding(target, sessions); !a.Off || !b.Off {
		t.Error("a limit of 0 doesn't turn the alert off")
	}
	target.BlockedMinutes = 1
	sessions[0].WaitingMs = 59_000
	if f := blockedFinding(target, sessions); f.Level != 0 {
		t.Errorf("under the limit: %+v", f)
	}
	for percent, want := range map[int64]int64{0: 0, 79: 0, 80: 80, 95: 90, 100: 100} {
		if f := connectionsFinding(percent, 100, percent); f.Level != want {
			t.Errorf("%d%%: level %d, want %d", percent, f.Level, want)
		}
	}
}

func TestNamesAreBoundedAndClean(t *testing.T) {
	t.Parallel()
	if got := clean("a\x00b\nc\xff" + strings.Repeat("é", 200)); strings.ContainsAny(got, "\x00\n\uFFFD") || len([]rune(got)) != maxNameLen {
		t.Errorf("clean = %q", got)
	}
}
