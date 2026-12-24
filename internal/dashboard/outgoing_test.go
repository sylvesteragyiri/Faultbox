package dashboard

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestOutgoingForm(t *testing.T) {
	form := func(host, query string) outgoingForm {
		r := httptest.NewRequestWithContext(t.Context(), "GET", "/outgoing?"+query, nil)
		r.SetPathValue("host", host)
		return parseOutgoingForm(r)
	}
	f := form("", "range=24h&q=+pay+&sort=p95")
	for got, want := range map[string]string{
		f.url():                              "/outgoing?q=pay&range=24h&sort=p95",
		f.LongestURL():                       "/outgoing?q=pay&sort=p95",
		f.SortURL(outgoingColumns[0]):        "/outgoing?q=pay&range=24h&sort=host",
		f.SortURL(f.Columns()[7]):            "/outgoing?dir=asc&q=pay&range=24h&sort=p95",
		f.HostURL("[::1]:8080"):              "/outgoing/%5B::1%5D:8080?range=24h",
		f.HostURL("*.myshopify.com"):         "/outgoing/%2A.myshopify.com?range=24h",
		form("", "range=2y&sort=drop").url(): "/outgoing",
	} {
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	if f.Longest() || !form("", "sort=host").Longest() {
		t.Error("the longest range is the one of 30 days, however the table is sorted")
	}
	h := form("pay.example.com", "sort=p95&range=1h&kind=failed&outcome=timed_out&page=3&q=ignored")
	for got, want := range map[string]string{
		h.url():                       "/outgoing/pay.example.com?kind=failed&outcome=timed_out&page=3&range=1h",
		h.RangeURL(outgoingRanges[2]): "/outgoing/pay.example.com?kind=failed&outcome=timed_out&range=7d",
		h.ClearURL():                  "/outgoing/pay.example.com?range=1h",
		h.ListURL():                   "/outgoing?range=1h",
	} {
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	if !h.Filtered() || f.Filtered() {
		t.Error("only the host page has sample filters")
	}
}

// A host that answers 4xx isn't failing; steps without calls have no rate.
func TestOutgoingCharts(t *testing.T) {
	start := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	busy := store.OutgoingTotals{Calls: 10, OK: 5, ClientError: 2, RateLimited: 1, ServerError: 1, TimedOut: 1, TotalMs: 1000, MaxMs: 180}
	calls, rate, duration := newOutgoingCharts(" per hour", []store.OutgoingPoint{
		{At: start, OutgoingTotals: busy}, {At: start.Add(time.Hour)},
	}, hourScale)
	if got := calls.Rows[0].Values; !slices.Equal(got, []int64{5, 2, 1, 2}) {
		t.Errorf("calls = %v, want OK, 4xx, 429 and failed", got)
	}
	if got := rate.Bars[0].Tip; got != "Mon 09:00 UTC · 20% failed: 2 of 10" {
		t.Errorf("rate tip = %q", got)
	}
	if got := rate.Bars[1].Tip; !strings.Contains(got, "No calls") {
		t.Errorf("a step without calls says %q", got)
	}
	if calls.Unit != "Hour (UTC)" || rate.Unit != calls.Unit || duration.Unit != calls.Unit || duration.Empty {
		t.Errorf("units = %q, %q, %q", calls.Unit, rate.Unit, duration.Unit)
	}
}

// Charts of hours and minutes name their steps by time, not by day.
func TestChartScales(t *testing.T) {
	start := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	steps := func(n int, step time.Duration) []store.DayCount {
		out := make([]store.DayCount, n)
		for i := range out {
			out[i] = store.DayCount{Day: start.Add(time.Duration(i) * step), Errors: 1}
		}
		return out
	}
	for _, tt := range []struct {
		name           string
		points         []store.DayCount
		scale          chartScale
		unit, row, tip string
		last           string
	}{
		{"minutes", steps(12, 5*time.Minute), minuteScale, "From (UTC)", "2026-12-14 09:05", "09:05 UTC · Calls: 1", "09:55"},
		{"hours", steps(24, time.Hour), hourScale, "Hour (UTC)", "2026-12-14 10:00", "Mon 10:00 UTC · Calls: 1", "08:00"},
		{"days", steps(7, 24*time.Hour), dayScale, "Day", "2026-12-15", "Tue 15 Dec · Calls: 1", "20 Dec"},
	} {
		c := newScaledBarChart("Calls", tt.points, []string{"Calls"}, jobChartW, requestChartH, tt.scale)
		if c.Unit != tt.unit || c.Rows[1].Day != tt.row || c.Bars[1].Tip != tt.tip || c.XLabels[len(c.XLabels)-1].Label != tt.last {
			t.Errorf("%s: unit %q, row %q, tip %q, last label %q", tt.name, c.Unit, c.Rows[1].Day, c.Bars[1].Tip, c.XLabels[len(c.XLabels)-1].Label)
		}
		for i := 1; i < len(c.XLabels); i++ {
			if gap := c.XLabels[i].X - c.XLabels[i-1].X; gap < 45 {
				t.Errorf("%s: labels are only %.0f units apart", tt.name, gap)
			}
		}
	}
}
