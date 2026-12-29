package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/pgmon"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// postgresServer is a row with a last check; used < 0 means it has none.
func postgresServer(id int64, name string, used, limit int64) postgresRow {
	r := postgresRow{PostgresStatus: store.PostgresStatus{Target: store.PostgresTarget{ID: id, Name: name, Enabled: true, LastChecked: time.Now()}}}
	if used >= 0 {
		r.State = &store.PostgresState{Connections: used, MaxConnections: limit, Blocked: used / 50, SizeBytes: 1000 - used}
	}
	r.Badge = postgresStateOf(r.Target)
	return r
}

func TestSortPostgresRows(t *testing.T) {
	failing := postgresServer(1, "failing", 1, 100)
	failing.Target.LastError = "PostgreSQL did not respond in time."
	paused := postgresServer(2, "Paused", 99, 100)
	paused.Target.Enabled = false
	for _, tc := range []struct {
		sort store.StatsSort
		asc  bool
		want string
	}{
		{store.SortState, false, "failing full big new Paused"},
		{store.SortState, true, "Paused new big full failing"},
		{store.SortName, true, "big failing full new Paused"},
		{sortPostgresConnections, false, "big Paused full failing new"},
		{sortPostgresConnections, true, "failing full Paused big new"}, // no figure: last either way
		{sortPostgresLimit, false, "Paused full big failing new"},
		{sortPostgresSize, true, "big Paused full failing new"},
	} {
		rows := []postgresRow{postgresServer(3, "big", 200, 1000), failing, postgresServer(4, "full", 85, 100), postgresServer(5, "new", -1, 0), paused}
		sortPostgresRows(rows, sortOrder{tc.sort, tc.asc})
		var got []string
		for _, r := range rows {
			got = append(got, r.Target.Name)
		}
		if s := strings.Join(got, " "); s != tc.want {
			t.Errorf("%s asc=%v: %s, want %s", tc.sort, tc.asc, s, tc.want)
		}
	}
}

func TestPostgresStateAndSummary(t *testing.T) {
	paused := postgresServer(1, "paused", 99, 100)
	paused.Target.Enabled = false
	paused.Badge = postgresStateOf(paused.Target)
	full := postgresServer(2, "full", 100, 100)
	full.Target.LastError = pgmon.ServerFull.Error()
	full.Badge = postgresStateOf(full.Target)
	if full.Badge.Label != "Full" || paused.Badge.Label != "Paused" {
		t.Errorf("badges: %+v, %+v", full.Badge, paused.Badge)
	}
	var sum postgresSummary
	for _, r := range []postgresRow{postgresServer(3, "a", 50, 100), full, postgresServer(4, "new", -1, 0), paused} {
		sum.add(r)
	}
	if sum.Total != 4 || sum.Paused != 1 || sum.Failing != 1 || sum.Connections != 150 || sum.Percent != 100 || sum.Fullest != "full" || sum.Warned != 1 || sum.Blocked != 3 {
		t.Errorf("summary = %+v", sum)
	}
}

// postgresTrend makes a trend of connections; -1 is a step without a check.
func postgresTrend(limit int64, used ...int64) []store.PostgresPoint {
	start := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	out := make([]store.PostgresPoint, len(used))
	for i, u := range used {
		out[i].At = start.Add(time.Duration(i) * 30 * time.Minute)
		if u >= 0 {
			s := store.PostgresState{Connections: u, MaxConnections: limit}
			out[i] = store.PostgresPoint{At: out[i].At, Checks: 1, Connections: u, MaxConnections: limit, Percent: s.Percent(), SizeBytes: 100 << 20 * (1 + int64(i)),
				LongestTxMs: 90_000, PostgresCounts: store.PostgresCounts{CoveredMs: 60_000, Commits: 90, Rollbacks: 10, BlocksHit: 995, BlocksRead: 5}}
		}
	}
	return out
}

// A server that wasn't checked counts with its last connections, but not with
// transactions it may not have had. A step without any check is a gap.
func TestPostgresCharts(t *testing.T) {
	a, b, paused := postgresServer(1, "a", 1, 100), postgresServer(2, "b", 1, 50), postgresServer(3, "paused", 1, 1)
	paused.Target.Enabled = false
	steps := postgresSteps([]postgresRow{a, b, paused}, map[int64][]store.PostgresPoint{
		1: postgresTrend(100, 40, -1, -1, 90), 2: postgresTrend(50, -1, 10, -1, 20), 3: postgresTrend(1, 1, 1, 1, 1),
	})
	connections, fullest, transactions := newPostgresCharts(steps, serverRanges[0])
	for i, want := range []string{
		"Fri 08:00 UTC · 40 connections", "Fri 08:30 UTC · 50 connections · 1 of 2 servers checked", "Fri 09:00 UTC · No checks", "Fri 09:30 UTC · 110 connections",
	} {
		if got := connections.Bars[i].Tip; got != want {
			t.Errorf("connections %d: %q, want %q", i, got, want)
		}
	}
	if got := fullest.Bars[3].Tip; got != "Fri 09:30 UTC · 90% · a" {
		t.Errorf("fullest: %q", got)
	}
	if got := transactions.Bars[1].Tip; got != "Fri 08:30 UTC · 100 a minute · 1 of 2 servers checked" {
		t.Errorf("transactions: %q", got)
	}
	if n := strings.Count(connections.Lines[0].Path, "M"); n != 2 {
		t.Errorf("the gap should break the line: %q", connections.Lines[0].Path)
	}
	if postgresSteps([]postgresRow{paused}, map[int64][]store.PostgresPoint{3: postgresTrend(1, 1)}) != nil {
		t.Error("only paused servers: nothing to draw")
	}
}

func TestPostgresServerCharts(t *testing.T) {
	points := postgresTrend(100, 40, -1, 90)
	points[0].PostgresCounts = store.PostgresCounts{} // the first check counts nothing
	c := newPostgresServerCharts(points, 100, serverRanges[0])
	if !c.LimitDrawn || c.PerMinute != 100 || c.RolledBack() != "10%" || c.HitRate() != "99.5%" || c.Growth != 200<<20 || c.PeakLongest != 90_000 {
		t.Fatalf("charts = %+v", c)
	}
	for got, want := range map[string]string{
		c.Connections.Bars[0].Tip: "Fri 08:00 UTC · 40 of 100 · 40% · 0 active, 0 idle in a transaction", c.Transactions.Bars[0].Tip: "Fri 08:00 UTC · Not counted yet",
		c.Hits.Bars[1].Tip: "Fri 08:30 UTC · No checks", c.Hits.Bars[2].Tip: "Fri 09:00 UTC · 99.5% from memory", c.Size.Bars[2].Tip: "Fri 09:00 UTC · 300.0 MiB",
	} {
		if got != want {
			t.Errorf("tip %q, want %q", got, want)
		}
	}
	empty := newPostgresServerCharts(postgresTrend(0, -1, -1), 0, serverRanges[0])
	if empty.RolledBack() != "" || empty.HitRate() != "" || empty.Growth != 0 {
		t.Errorf("without checks: %+v", empty)
	}
}

func TestMillisScale(t *testing.T) {
	for _, tc := range []struct {
		highest int64
		want    string
	}{
		{0, "0 ms, 1 s"}, {3200, "0 ms, 1 s, 2 s, 3 s, 4 s"}, {412_000, "0 ms, 2 min, 4 min, 6 min, 8 min"}, {90_000_000, "0 ms, 12 h, 24 h, 36 h"},
		{900_000_000, "0 ms, 96 h, 192 h, 288 h"},
	} {
		top, step := millisScale(tc.highest)
		var labels []string
		for v := int64(0); v <= top; v += step {
			labels = append(labels, durationText(v))
		}
		if got := strings.Join(labels, ", "); got != tc.want {
			t.Errorf("%d: %s, want %s", tc.highest, got, tc.want)
		}
	}
}

func TestSignedBytes(t *testing.T) {
	for n, want := range map[int64]string{0: "±0", 1536: "+1.5 KiB", -5 << 20: "−5.0 MiB"} {
		if got := signedBytes(n); got != want {
			t.Errorf("%d: %q", n, got)
		}
	}
}
