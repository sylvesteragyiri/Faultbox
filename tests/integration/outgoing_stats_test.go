package integration

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// outgoingClock is a fixed time in the middle of a 5-minute period.
var outgoingClock = time.Date(2026, 12, 14, 15, 32, 10, 0, time.UTC)

var (
	lastHour = store.OutgoingWindow{Recent: time.Hour}
	lastDay  = store.OutgoingWindow{Recent: 24 * time.Hour}
	lastWeek = store.OutgoingWindow{Days: 7}
)

func openOutgoingStore(t *testing.T) (*store.Store, store.Project, store.Project) {
	t.Helper()
	st, _ := openStoreWithDB(t)
	st.SetClock(func() time.Time { return outgoingClock })
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	billing, _ := testutil.NewProjectKey(t, st, "Billing")
	return st, shop, billing
}

func TestOutgoingWindowsAddUpToTheirCharts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, shop, billing := openOutgoingStore(t)

	down := outgoingCount("sms.example.com", 1, 80, outgoingClock.Add(-3*time.Hour))
	down.TimedOut, down.ServerError, down.ClientError = 2, 1, 4
	down.Buckets[3] = 8
	ingestCalls(t, st, shop.ID, store.TelemetryBatch{Outgoing: []store.NewOutgoingCount{
		outgoingCount("pay.example.com", 5, 80, outgoingClock),
		outgoingCount("pay.example.com", 7, 80, outgoingClock.Add(-56*time.Minute)), // 14:36, in the hour's first period
		outgoingCount("pay.example.com", 9, 80, outgoingClock.Add(-58*time.Minute)), // 14:34, just outside it
		down, // 12:32
		outgoingCount("pay.example.com", 100, 80, outgoingClock.Add(-4*24*time.Hour)),
		outgoingCount("pay.example.com", 1000, 80, outgoingClock.Add(-8*24*time.Hour)),
	}})
	ingestCalls(t, st, billing.ID, store.TelemetryBatch{Outgoing: []store.NewOutgoingCount{outgoingCount("pay.example.com", 50, 80, outgoingClock)}})

	sc := store.TelemetryScope{ProjectID: shop.ID}
	for _, tt := range []struct {
		name          string
		window        store.OutgoingWindow
		scope         store.TelemetryScope
		host          string
		calls, failed int64
		points        int
		first, last   string
	}{
		{"hour", lastHour, sc, "", 12, 0, 12, "14:35", "15:30"},
		{"day", lastDay, sc, "", 29, 3, 24, "16:00", "15:00"},
		{"week", lastWeek, sc, "", 129, 3, 7, "00:00", "00:00"},
		{"one host", lastDay, sc, "sms.example.com", 8, 3, 24, "16:00", "15:00"},
		{"every project", lastHour, store.TelemetryScope{}, "", 62, 0, 12, "14:35", "15:30"},
		{"another environment", lastWeek, store.TelemetryScope{ProjectID: shop.ID, Environment: "staging"}, "", 0, 0, 7, "00:00", "00:00"},
		{"unknown host", lastWeek, sc, "nope.example.com", 0, 0, 7, "00:00", "00:00"},
	} {
		sum, trend, err := st.OutgoingOverview(ctx, tt.scope, tt.window, tt.host)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		var calls, failed int64
		for _, p := range trend {
			calls, failed = calls+p.Calls, failed+p.Failures()
		}
		if sum.Calls != tt.calls || sum.Failures() != tt.failed || calls != tt.calls || failed != tt.failed {
			t.Errorf("%s: summary %d/%d, chart %d/%d, want %d/%d", tt.name, sum.Calls, sum.Failures(), calls, failed, tt.calls, tt.failed)
		}
		if len(trend) != tt.points || trend[0].At.Format("15:04") != tt.first || trend[len(trend)-1].At.Format("15:04") != tt.last {
			t.Errorf("%s: %d points from %s to %s", tt.name, len(trend), trend[0].At, trend[len(trend)-1].At)
		}
	}
	// 12:32 falls in the 12:00 bar, three before the last.
	_, trend, _ := st.OutgoingOverview(ctx, sc, lastDay, "")
	if p := trend[len(trend)-4]; p.Calls != 8 || p.Failures() != 3 || p.ClientError != 4 || p.TimedOut != 2 || p.P95Ms() == 0 || p.At.Hour() != 12 {
		t.Errorf("12:00 bar = %+v", p)
	}
}

func TestOutgoingHostsOrderAndSearch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, shop, _ := openOutgoingStore(t)

	host := func(name string, ok, failed int64, bucket int, ms int64) store.NewOutgoingCount {
		c := store.NewOutgoingCount{Environment: "production", Host: name, OK: ok, ServerError: failed, MaxMs: ms, TotalMs: (ok + failed) * ms, At: outgoingClock}
		c.Buckets[bucket] = ok + failed
		return c
	}
	slow := host("slow.example.com", 90, 0, 1, 20) // mostly fast, but 10 in 100 take up to 5 s
	slow.OK, slow.ClientError, slow.MaxMs, slow.TotalMs = 95, 5, 4200, 90*20+10*4200
	slow.Buckets[8] = 10
	down := host("down.example.com", 1, 9, 3, 90) // 90%
	down.OK, down.RateLimited, down.ServerError, down.TimedOut = 0, 1, 6, 3
	ingestCalls(t, st, shop.ID, store.TelemetryBatch{Outgoing: []store.NewOutgoingCount{
		host("busy.example.com", 970, 30, 2, 50), // 3%
		down,
		host("steady.example.com", 200, 0, 5, 450),
		slow,
	}})

	sc := store.TelemetryScope{ProjectID: shop.ID}
	for _, tt := range []struct {
		sort   store.StatsSort
		asc    bool
		search string
		want   string
	}{
		{store.SortFailing, false, "", "busy down steady slow"},
		{store.SortFailing, true, "", "steady slow down busy"}, // ties still go to the busier
		{"unknown", false, "", "busy down steady slow"},
		{store.SortHost, true, "", "busy down slow steady"},
		{store.SortHost, false, "", "steady slow down busy"},
		{store.SortRate, false, "", "down busy steady slow"},
		{store.SortBusiest, false, "", "busy steady slow down"},
		{store.SortBusiest, true, "", "down slow steady busy"},
		{store.SortP95, false, "", "slow steady down busy"}, // not by average
		{store.SortMax, true, "", "busy down steady slow"},
		{store.SortClientError, false, "", "slow busy steady down"},
		{store.SortRateLimited, false, "", "down busy steady slow"},
		{store.SortTimeouts, false, "", "down busy steady slow"},
		{store.SortFailing, false, "DOWN", "down"},
		{store.SortFailing, false, "100%", ""}, // a literal percent sign
	} {
		for _, w := range []store.OutgoingWindow{lastHour, lastWeek} {
			hosts, total, err := st.OutgoingHosts(ctx, sc, w, store.StatsQuery{Search: tt.search, Sort: tt.sort, Asc: tt.asc, Limit: 50})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, h := range hosts {
				got = append(got, strings.TrimSuffix(h.Host, ".example.com"))
			}
			if strings.Join(got, " ") != tt.want || total != len(got) {
				t.Errorf("sort %s (asc %v), search %q = %v of %d, want %s", tt.sort, tt.asc, tt.search, got, total, tt.want)
			}
		}
	}
	hosts, total, _ := st.OutgoingHosts(ctx, sc, lastHour, store.StatsQuery{Sort: store.SortP95, Limit: 1})
	if len(hosts) != 1 || total != 4 || hosts[0].P50Ms() != 25 || hosts[0].P95Ms() != 4200 || hosts[0].AvgMs() != 438 {
		t.Errorf("slowest host = %+v (p50 %d, p95 %d, average %d)", hosts, hosts[0].P50Ms(), hosts[0].P95Ms(), hosts[0].AvgMs())
	}
}

func TestOutgoingP95LimitIsExact(t *testing.T) {
	t.Parallel()
	// 100 calls, `slower` of them in the bucket above 1 s.
	totals := func(slower int64) store.OutgoingTotals {
		t := store.OutgoingTotals{Calls: 100, MaxMs: 1100}
		t.D[6], t.D[7] = 100-slower, slower
		return t
	}
	for _, tt := range []struct {
		slower int64
		over   bool
	}{{0, false}, {5, false}, {6, true}, {100, true}} {
		if got := totals(tt.slower).OverP95(1000); got != tt.over {
			t.Errorf("%d of 100 calls over 1 s: OverP95 = %v", tt.slower, got)
		}
	}
	if totals(100).OverP95(2500) {
		t.Error("calls of 1.1 s are not over 2.5 s, though they share its bucket")
	}
	if (store.OutgoingTotals{}).OverP95(250) || (store.OutgoingTotals{}).OverFailureRate(1) {
		t.Error("no calls are over no limit")
	}
}

func TestOutgoingSamplesFilterPageAndLink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, shop, billing := openOutgoingStore(t)

	// An error reported by the same request, in this project and in another.
	e := newEvent(shop.ID, strings.Repeat("a", 64), outgoingClock)
	e.CorrelationID = "req-1"
	other := newEvent(billing.ID, strings.Repeat("b", 64), outgoingClock)
	other.CorrelationID = "req-2"
	res, err := st.IngestBatch(ctx, []store.NewEvent{e, other})
	if err != nil {
		t.Fatal(err)
	}

	var samples []store.NewOutgoingSample
	for i := range 30 {
		samples = append(samples, outgoingCall("pay.example.com", store.OutgoingOK, outgoingClock.Add(-time.Duration(i+5)*time.Minute)))
	}
	linked := outgoingCall("pay.example.com", store.OutgoingServerError, outgoingClock.Add(-time.Minute))
	linked.CorrelationID = "req-1"
	unlinked := outgoingCall("pay.example.com", store.OutgoingTimedOut, outgoingClock.Add(-2*time.Minute))
	unlinked.CorrelationID = "req-2" // the other project's request
	old := outgoingCall("pay.example.com", store.OutgoingTimedOut, outgoingClock.Add(-3*24*time.Hour))
	ingestCalls(t, st, shop.ID, store.TelemetryBatch{OutgoingSamples: append(samples, linked, unlinked, old, outgoingCall("sms.example.com", store.OutgoingOK, outgoingClock))})

	base := store.OutgoingSampleFilter{TelemetryScope: store.TelemetryScope{ProjectID: shop.ID}, Window: lastDay, Host: "pay.example.com"}
	list := func(edit func(*store.OutgoingSampleFilter)) store.OutgoingSamplePage {
		t.Helper()
		f := base
		edit(&f)
		page, err := st.OutgoingSamples(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	page := list(func(*store.OutgoingSampleFilter) {})
	if len(page.Samples) != 25 || !page.HasNext || page.Samples[0].IssueID != res[0].IssueID || page.Samples[1].IssueID != 0 {
		t.Fatalf("first page: %d samples, next %v, issues %d and %d", len(page.Samples), page.HasNext, page.Samples[0].IssueID, page.Samples[1].IssueID)
	}
	if page.Samples[1].Status != nil || page.Samples[2].Status == nil || *page.Samples[2].Status != 200 {
		t.Error("a timeout has no status; an answered call keeps its own")
	}
	for name, tt := range map[string]struct {
		edit func(*store.OutgoingSampleFilter)
		want int
	}{
		"second page":      {func(f *store.OutgoingSampleFilter) { f.Page = 2 }, 7},
		"past the end":     {func(f *store.OutgoingSampleFilter) { f.Page = 9 }, 0},
		"failed":           {func(f *store.OutgoingSampleFilter) { f.Kind = store.OutgoingKindFailed }, 2},
		"failed, all week": {func(f *store.OutgoingSampleFilter) { f.Kind, f.Window = store.OutgoingKindFailed, lastWeek }, 3},
		"one outcome":      {func(f *store.OutgoingSampleFilter) { f.Outcome = store.OutgoingTimedOut }, 1},
		"slow and timed out": {func(f *store.OutgoingSampleFilter) {
			f.Kind, f.Outcome = store.OutgoingKindSlow, store.OutgoingTimedOut
		}, 0},
		"another environment": {func(f *store.OutgoingSampleFilter) { f.Environment = "staging" }, 0},
		"another project":     {func(f *store.OutgoingSampleFilter) { f.ProjectID = billing.ID }, 0},
		"another host":        {func(f *store.OutgoingSampleFilter) { f.Host = "sms.example.com" }, 1},
	} {
		if got := len(list(tt.edit).Samples); got != tt.want {
			t.Errorf("%s: %d samples, want %d", name, got, tt.want)
		}
	}
}

func TestOutgoingSampleListsUseIndexes(t *testing.T) {
	t.Parallel()
	st, shop, _ := openOutgoingStore(t)
	for _, project := range []int64{0, shop.ID} {
		for _, kind := range []string{"", store.OutgoingKindFailed, store.OutgoingKindSlow} {
			plan, err := st.ExplainOutgoingSamples(context.Background(), store.OutgoingSampleFilter{
				TelemetryScope: store.TelemetryScope{ProjectID: project}, Window: lastWeek, Host: "pay.example.com", Kind: kind,
			})
			if err != nil {
				t.Fatal(err)
			}
			text := strings.Join(plan, "\n")
			byHost := strings.Contains(text, "idx_app_outgoing_samples_recent (host=?") || strings.Contains(text, "idx_app_outgoing_samples_host (project_id=? AND host=?")
			if strings.Contains(text, "SCAN") || !byHost || !strings.Contains(text, "idx_events_correlation") {
				t.Errorf("project %d, kind %q reads whole tables:\n%s", project, kind, text)
			}
		}
	}
}

func TestKnownEnvironmentsIncludeOutgoingCalls(t *testing.T) {
	t.Parallel()
	st, shop, _ := openOutgoingStore(t)
	c := outgoingCount("pay.example.com", 1, 80, outgoingClock)
	c.Environment = "canary"
	ingestCalls(t, st, shop.ID, store.TelemetryBatch{Outgoing: []store.NewOutgoingCount{c}})
	envs, err := st.KnownEnvironments(context.Background(), shop.ID)
	if err != nil || !strings.Contains(fmt.Sprint(envs), "canary") {
		t.Errorf("environments = %v, %v", envs, err)
	}
}

// An app whose clock is a few minutes ahead reports a period that hasn't
// started here. Its calls count in the last step, in the totals and per host.
func TestOutgoingCallsFromAClockThatIsAhead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, shop, _ := openOutgoingStore(t)
	ingestCalls(t, st, shop.ID, store.TelemetryBatch{Outgoing: []store.NewOutgoingCount{
		outgoingCount("pay.example.com", 4, 80, outgoingClock), outgoingCount("pay.example.com", 3, 80, outgoingClock.Add(7*time.Minute)),
	}})
	for _, w := range []store.OutgoingWindow{lastHour, lastDay, lastWeek} {
		sum, trend, err := st.OutgoingOverview(ctx, store.TelemetryScope{}, w, "")
		if err != nil || sum.Calls != 7 || trend[len(trend)-1].Calls != 7 {
			t.Errorf("%+v: %d calls, last step %+v, %v", w, sum.Calls, trend[len(trend)-1], err)
		}
		hosts, _, err := st.OutgoingHosts(ctx, store.TelemetryScope{}, w, store.StatsQuery{Limit: 50})
		if err != nil || len(hosts) != 1 || hosts[0].Calls != 7 {
			t.Errorf("%+v: hosts %+v, %v", w, hosts, err)
		}
	}
}

// Each range reads the totals of its chart's step, by time, and one host's
// page reads only that host's rows. The 24-hour range used to read a day of
// 5-minute totals, which took seconds with many hosts on half a CPU core.
func TestOutgoingPagesReadTheirStepsTotals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, shop, _ := openOutgoingStore(t)
	for _, tt := range []struct {
		window store.OutgoingWindow
		table  string
	}{
		{lastHour, "app_outgoing_counts "},
		{lastDay, "app_outgoing_hourly_counts "},
		{lastWeek, "app_outgoing_daily_counts "},
	} {
		for _, sc := range []store.TelemetryScope{{}, {ProjectID: shop.ID}, {ProjectID: shop.ID, Environment: "production"}} {
			plans := map[string][]string{}
			var err error
			if plans["overview"], err = st.ExplainOutgoingOverview(ctx, sc, tt.window, ""); err != nil {
				t.Fatal(err)
			}
			if plans["hosts"], err = st.ExplainOutgoingHosts(ctx, sc, tt.window, store.StatsQuery{Search: "pay", Limit: 50}); err != nil {
				t.Fatal(err)
			}
			for name, plan := range plans {
				text := strings.Join(plan, "\n")
				if !strings.Contains(text, "SEARCH "+tt.table) || strings.Contains(text, "SCAN") || strings.Contains(text, "_host") {
					t.Errorf("%+v %+v %s should search %sby time:\n%s", tt.window, sc, name, tt.table, text)
				}
			}
			if tt.window == lastHour {
				continue // a few rows per host; the 5-minute totals have no host index
			}
			plan, err := st.ExplainOutgoingOverview(ctx, sc, tt.window, "pay.example.com")
			if err != nil {
				t.Fatal(err)
			}
			if text := strings.Join(plan, "\n"); !strings.Contains(text, "_host (host=?") {
				t.Errorf("%+v %+v one host's overview should use the host index:\n%s", tt.window, sc, text)
			}
		}
	}
}
