package dashboard

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestRedisView(t *testing.T) {
	for query, want := range map[string]string{
		"":                             "/redis",
		"range=24h&sort=state":         "/redis",
		"range=7d":                     "/redis?range=7d",
		"range=1y&sort=secret":         "/redis",
		"sort=memory&dir=asc":          "/redis?dir=asc&sort=memory",
		"sort=name&dir=desc&range=30d": "/redis?dir=desc&range=30d&sort=name",
	} {
		r := httptest.NewRequestWithContext(t.Context(), "GET", "/redis?"+query, nil)
		v := parseServerView(r, redisPath, redisPath, redisColumns)
		v.sortOrder = parseSortOrder(r.URL.Query(), redisColumns, store.SortState)
		if got := v.url(); got != want {
			t.Errorf("%q: %s, want %s", query, got, want)
		}
	}
	v := parseServerView(httptest.NewRequestWithContext(t.Context(), "GET", "/redis?range=7d&sort=memory", nil), redisPath, redisPath, redisColumns)
	if got := v.ServerURL(3); got != "/redis/3?range=7d" {
		t.Errorf("a server keeps only the range: %s", got)
	}
	if v.Longest() || v.LongestURL() != "/redis?range=30d" {
		t.Errorf("longest: %s", v.LongestURL())
	}
}

// redisServer is a row with a last check; used < 0 means it has none.
func redisServer(name string, used, limit int64) redisRow {
	r := redisRow{RedisStatus: store.RedisStatus{Target: store.RedisTarget{Name: name, Enabled: true, LastChecked: time.Now()}}}
	if used >= 0 {
		r.Latest = &store.RedisSample{UsedMemory: used, MaxMemory: limit, ConnectedClients: used / 10, KeyCount: used}
	}
	r.State = redisStateOf(r.Target)
	return r
}

func TestSortRedisRows(t *testing.T) {
	failing := redisServer("failing", 10, 100)
	failing.Target.LastError = "Redis did not respond in time."
	paused := redisServer("Paused", 99, 100)
	paused.Target.Enabled = false
	for _, tc := range []struct {
		sort store.StatsSort
		asc  bool
		want string
	}{
		{store.SortState, false, "failing full big new Paused"},
		{store.SortState, true, "Paused big new full failing"},
		{store.SortName, true, "big failing full new Paused"},
		{store.SortMemory, false, "big Paused full failing new"},
		{store.SortMemory, true, "failing full Paused big new"}, // no figure: last either way
		{sortRedisLimit, false, "Paused full failing big new"},
		{sortRedisLimit, true, "failing full Paused big new"},
	} {
		rows := []redisRow{redisServer("big", 500, 0), failing, redisServer("full", 85, 100), redisServer("new", -1, 0), paused}
		sortRedisRows(rows, sortOrder{tc.sort, tc.asc})
		var got []string
		for _, r := range rows {
			got = append(got, r.Target.Name)
		}
		if s := strings.Join(got, " "); s != tc.want {
			t.Errorf("%s asc=%v: %s, want %s", tc.sort, tc.asc, s, tc.want)
		}
	}
}

func TestRedisSummary(t *testing.T) {
	paused := redisServer("paused", 99, 100)
	paused.Target.Enabled = false
	paused.State = redisStateOf(paused.Target)
	var sum redisSummary
	for _, r := range []redisRow{redisServer("a", 50, 100), redisServer("b", 80, 100), redisServer("c", 900, 0), redisServer("new", -1, 0), paused} {
		sum.add(r)
	}
	if sum.Total != 5 || sum.Paused != 1 || sum.UsedMemory != 1030 || sum.Clients != 103 || sum.Percent != 80 || sum.Fullest != "b" || sum.Warned != 1 {
		t.Errorf("summary = %+v", sum)
	}
}

// redisTrend makes a trend of memory use; -1 is a step without a check.
func redisTrend(limit int64, used ...int64) []store.RedisPoint {
	start := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	out := make([]store.RedisPoint, len(used))
	for i, u := range used {
		out[i].At = start.Add(time.Duration(i) * 30 * time.Minute)
		if u >= 0 {
			s := store.RedisSample{UsedMemory: u, MaxMemory: limit}
			out[i] = store.RedisPoint{At: out[i].At, Checks: 1, UsedMemory: u, MaxMemory: limit, Percent: s.Percent(), Clients: 2, Keys: u}
		}
	}
	return out
}

// A server that wasn't checked counts with its last figures, a paused one not
// at all, and a step without any check is a gap.
func TestRedisCharts(t *testing.T) {
	a, b, paused := redisServer("a", 1, 100), redisServer("b", 1, 0), redisServer("paused", 1, 1)
	a.Target.ID, b.Target.ID, paused.Target.ID, paused.Target.Enabled = 1, 2, 3, false
	steps := redisSteps([]redisRow{a, b, paused}, map[int64][]store.RedisPoint{
		1: redisTrend(100<<20, 40<<20, -1, -1, 90<<20),
		2: redisTrend(0, -1, 10<<20, -1, 20<<20),
		3: redisTrend(1, 1, 1, 1, 1),
	})
	memory, fullest, clients := newRedisCharts(steps, serverRanges[0])
	for i, want := range []string{
		"Fri 08:00 UTC · 40.0 MiB",
		"Fri 08:30 UTC · 50.0 MiB · 1 of 2 servers checked",
		"Fri 09:00 UTC · No checks",
		"Fri 09:30 UTC · 110.0 MiB",
	} {
		if got := memory.Bars[i].Tip; got != want {
			t.Errorf("memory %d: %q, want %q", i, got, want)
		}
	}
	if got := fullest.Bars[1].Tip; got != "Fri 08:30 UTC · No server with a limit" {
		t.Errorf("fullest: %q", got)
	}
	if got := fullest.Bars[3].Tip; got != "Fri 09:30 UTC · 90% · a" {
		t.Errorf("fullest: %q", got)
	}
	if got := clients.Bars[3].Tip; got != "Fri 09:30 UTC · 4 clients" {
		t.Errorf("clients: %q", got)
	}
	if n := strings.Count(memory.Lines[0].Path, "M"); n != 2 {
		t.Errorf("the gap should break the line: %q", memory.Lines[0].Path)
	}
	if last := fullest.Ticks[len(fullest.Ticks)-1]; last.Label != "100%" || last.Y != fullest.PlotTop {
		t.Errorf("percentages end at 100%%: %+v", last)
	}
	if redisSteps([]redisRow{paused}, map[int64][]store.RedisPoint{3: redisTrend(1, 1)}) != nil {
		t.Error("only paused servers: nothing to draw")
	}
}

func TestRedisServerCharts(t *testing.T) {
	c := newRedisServerCharts(redisTrend(100<<20, 40<<20, 90<<20, 80<<20), 100<<20, serverRanges[0])
	if !c.LimitDrawn || c.PeakMemory != 90<<20 || c.PeakClients != 2 || len(c.Memory.Lines) != 2 || c.Memory.Lines[0].Class != "chart-limit" {
		t.Fatalf("a near limit is drawn: %+v", c)
	}
	if got := c.Memory.Bars[1].Tip; got != "Fri 08:30 UTC · 90.0 MiB · 90% of 100.0 MiB" {
		t.Errorf("tip: %q", got)
	}
	// Against a distant limit the line would lie flat on the axis.
	if c := newRedisServerCharts(redisTrend(8<<30, 10<<20, 12<<20), 8<<30, serverRanges[0]); c.LimitDrawn || len(c.Memory.Lines) != 1 {
		t.Errorf("a distant limit isn't drawn: %+v", c.Memory.Lines)
	}
	if c := newRedisServerCharts(redisTrend(0, 0), 0, serverRanges[0]); c.LimitDrawn || c.Memory.Empty || len(c.Memory.Lines[0].Dots) != 1 {
		t.Errorf("a single empty server: %+v", c.Memory)
	}
}

func TestBytesScale(t *testing.T) {
	for _, tc := range []struct {
		highest int64
		want    string // the axis labels
	}{
		{0, "0 B, 1 KiB"},
		{110 << 20, "0 B, 32 MiB, 64 MiB, 96 MiB, 128 MiB"},
		{512 << 20, "0 B, 128 MiB, 256 MiB, 384 MiB, 512 MiB"},
		{1400 << 20, "0 B, 512 MiB, 1 GiB, 1.5 GiB"},
	} {
		top, step := bytesScale(tc.highest)
		var labels []string
		for v := int64(0); v <= top; v += step {
			labels = append(labels, axisBytes(v))
		}
		if got := strings.Join(labels, ", "); got != tc.want {
			t.Errorf("%d: %s, want %s", tc.highest, got, tc.want)
		}
	}
}
