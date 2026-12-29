package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// typesenseServer is a row with a last check; memory < 0 means it has none.
func typesenseServer(id int64, name string, memory, disk int64) typesenseRow {
	r := typesenseRow{TypesenseStatus: store.TypesenseStatus{Target: store.TypesenseTarget{ID: id, Name: name, Enabled: true, LastChecked: time.Now()}}}
	if memory >= 0 {
		r.State = &store.TypesenseState{MemoryUsed: memory, MemoryTotal: 100, DiskUsed: disk, DiskTotal: 100, SearchRate: 200 - memory, SearchUs: -1}
	}
	r.Badge = typesenseStateOf(r.TypesenseStatus)
	return r
}

func TestSortTypesenseRows(t *testing.T) {
	failing := typesenseServer(1, "failing", 1, 1)
	failing.Target.LastError = "Typesense did not respond in time."
	sick := typesenseServer(2, "sick", 2, 2)
	sick.State.Problem = store.TypesenseOutOfDisk
	sick.State.SearchUs = 5
	paused := typesenseServer(3, "Paused", 99, 99)
	paused.Target.Enabled = false
	for _, tc := range []struct {
		sort store.StatsSort
		asc  bool
		want string
	}{
		{store.SortState, false, "failing sick disky full new Paused"},
		{store.SortName, true, "disky failing full new Paused sick"},
		{sortTypesenseMemory, false, "Paused full disky sick failing new"},
		{sortTypesenseMemory, true, "failing sick disky full Paused new"}, // no figure: last either way
		{sortTypesenseDisk, false, "Paused disky full sick failing new"},
		{sortTypesenseSearches, true, "Paused full disky sick failing new"},
	} {
		rows := []typesenseRow{typesenseServer(4, "full", 80, 10), failing, typesenseServer(5, "new", -1, 0), sick, typesenseServer(6, "disky", 20, 90), paused}
		sortTypesenseRows(rows, sortOrder{tc.sort, tc.asc})
		var got []string
		for _, r := range rows {
			got = append(got, r.Target.Name)
		}
		if s := strings.Join(got, " "); s != tc.want {
			t.Errorf("%s asc=%v: %s, want %s", tc.sort, tc.asc, s, tc.want)
		}
	}
	// Only one server had searches to time.
	rows := []typesenseRow{typesenseServer(4, "full", 80, 10), sick}
	if sortTypesenseRows(rows, sortOrder{sortTypesenseTime, true}); rows[0].Target.Name != "sick" {
		t.Error("a server without a search time comes first")
	}
}

func TestTypesenseStateAndSummary(t *testing.T) {
	sick, waiting := typesenseServer(1, "sick", 95, 5), typesenseServer(2, "waiting", -1, 0)
	sick.State.Problem = store.TypesenseNotReady
	paused := typesenseServer(3, "paused", 99, 99)
	paused.Target.Enabled = false
	failing := typesenseServer(4, "failing", 10, 85)
	failing.Target.LastError = "x"
	sum := newTypesenseSummary()
	for want, r := range map[string]typesenseRow{"Not ready": sick, "Waiting": waiting, "Paused": paused, "Failing": failing, "Healthy": typesenseServer(5, "ok", 1, 1)} {
		if got := typesenseStateOf(r.TypesenseStatus).Label; got != want {
			t.Errorf("%s: %s, want %s", r.Target.Name, got, want)
		}
		sum.add(r)
	}
	want := typesenseSummary{Total: 5, Failing: 1, Unhealthy: 1, Paused: 1, Waiting: 1, Memory: 95, MemoryOf: "sick", Disk: 85, DiskOf: "failing", Warned: 2, Searches: 105 + 199, PeakSearches: -1} // not the failing one's
	if sum != want {
		t.Errorf("summary = %+v\nwant      %+v", sum, want)
	}
	for problem := range typesenseProblems {
		if p := typesenseProblems[problem]; p.Label == "" || p.Text == "" {
			t.Errorf("%s has no words", problem)
		}
	}
}

// typesenseTrend makes a trend of memory; -1 is a step without a check, and -2
// one in which nothing was reported.
func typesenseTrend(memory ...int64) []store.TypesensePoint {
	start := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	out := make([]store.TypesensePoint, len(memory))
	for i, m := range memory {
		out[i].At = start.Add(time.Duration(i) * 30 * time.Minute)
		switch m {
		case -1:
		case -2:
			out[i] = store.TypesensePoint{At: out[i].At, Checks: 1, MemoryPercent: -1, MemoryUsed: -1, MemoryTotal: -1, ProcessMemory: -1, SwapUsed: -1, DiskPercent: -1, DiskUsed: -1, DiskTotal: -1,
				CPUPercent: -1, SearchRate: -1, SearchUs: -1, WriteRate: -1, WriteUs: -1, QueuedWrites: -1}
		default:
			out[i] = store.TypesensePoint{At: out[i].At, Checks: 1, MemoryPercent: m, MemoryUsed: m << 30, MemoryTotal: 100 << 30, ProcessMemory: m << 29, DiskPercent: 5, DiskUsed: 5 << 30, DiskTotal: 100 << 30,
				CPUPercent: 7, SearchRate: 15, SearchUs: 1500, WriteRate: 0, WriteUs: -1}
		}
	}
	return out
}

func TestTypesenseCharts(t *testing.T) {
	a, b, paused := typesenseServer(1, "a", 1, 1), typesenseServer(2, "b", 1, 1), typesenseServer(3, "paused", 1, 1)
	paused.Target.Enabled = false
	steps := typesenseSteps([]typesenseRow{a, b, paused}, map[int64][]store.TypesensePoint{
		1: typesenseTrend(40, -1, -1, 90, -2), 2: typesenseTrend(50, 10, -1, 20, -1), 3: typesenseTrend(99, 99, 99, 99, 99),
	})
	memory, disk, searches := newTypesenseCharts(steps, serverRanges[0])
	for i, want := range []string{"Fri 08:00 UTC · 50% · b", "Fri 08:30 UTC · 10% · b", "Fri 09:00 UTC · No checks", "Fri 09:30 UTC · 90% · a", "Fri 10:00 UTC · Not reported"} {
		if got := memory.Bars[i].Tip; got != want {
			t.Errorf("memory %d: %q, want %q", i, got, want)
		}
	}
	for got, want := range map[string]string{
		disk.Bars[0].Tip: "Fri 08:00 UTC · 5% · a", searches.Bars[0].Tip: "Fri 08:00 UTC · 3 a second", searches.Bars[1].Tip: "Fri 08:30 UTC · 1.5 a second · 1 of 2 servers checked",
	} {
		if got != want {
			t.Errorf("tip %q, want %q", got, want)
		}
	}
	if typesenseSteps([]typesenseRow{paused}, map[int64][]store.TypesensePoint{3: typesenseTrend(1, 1)}) != nil {
		t.Error("only paused servers: nothing to draw")
	}
}

func TestTypesenseServerCharts(t *testing.T) {
	state := store.TypesenseState{MemoryTotal: 100 << 30, DiskTotal: 100 << 30}
	c := newTypesenseServerCharts(typesenseTrend(40, -1, 90, -2), state, 50<<30, serverRanges[0])
	if !c.MemoryDrawn || !c.LimitDrawn || c.DiskDrawn || c.PeakProcess != 45<<30 || c.PeakSearches != 15 || c.PeakTime != 1500 || c.PeakWrites != 0 || c.PeakWriteTime != -1 {
		t.Fatalf("charts = %+v", c)
	}
	for got, want := range map[string]string{
		c.Memory.Bars[0].Tip: "Fri 08:00 UTC · 40.0 GiB of 100.0 GiB", c.Memory.Bars[1].Tip: "Fri 08:30 UTC · No checks", c.Memory.Bars[3].Tip: "Fri 09:30 UTC · Not reported",
		c.Process.Bars[2].Tip: "Fri 09:00 UTC · 45.0 GiB of 50.0 GiB", c.WriteTime.Bars[0].Tip: "Fri 08:00 UTC · No writes", c.SearchTime.Bars[0].Tip: "Fri 08:00 UTC · 1.5 ms",
	} {
		if got != want {
			t.Errorf("tip %q, want %q", got, want)
		}
	}
	if none := newTypesenseServerCharts(typesenseTrend(-1, -2), store.TypesenseState{MemoryTotal: -1, DiskTotal: -1}, 0, serverRanges[0]); none.MemoryDrawn || none.LimitDrawn || none.PeakSwap != -1 {
		t.Errorf("without figures: %+v", none)
	}
}

func TestTypesenseFigureText(t *testing.T) {
	for _, tc := range []struct {
		kind string
		n    int64
		want string
	}{
		{"rate", 0, "0"}, {"rate", 4, "0.4"}, {"rate", 246, "24.6"}, {"rate", 250, "25"}, {"rate", 12_345, compact(1235)}, {"rate", -1, "—"},
		{"percent", 0, "0%"}, {"bytes", 1 << 30, "1.0 GiB"}, {"bytes", -1, "—"}, {"micros", 1500, "1.5 ms"}, {"count", 7, "7"}, {"count", -1, "—"},
	} {
		if got := figureText(tc.kind, tc.n); got != tc.want {
			t.Errorf("%s %d: %q, want %q", tc.kind, tc.n, got, tc.want)
		}
	}
}
