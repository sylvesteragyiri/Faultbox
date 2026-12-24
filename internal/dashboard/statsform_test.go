package dashboard

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestStatsForm(t *testing.T) {
	form := func(query string) statsForm {
		return parseStatsForm(httptest.NewRequestWithContext(t.Context(), "GET", "/cache?"+query, nil), "/cache", 30, cacheSorts)
	}
	f := form("q=+otp+&sort=misses")
	if f.Q != "otp" || f.Sort != "misses" {
		t.Fatalf("form = %+v", f)
	}
	if got, want := f.RangeURL(7), "/cache?q=otp&range=7d&sort=misses"; got != want {
		t.Errorf("RangeURL = %s, want %s", got, want)
	}
	if got, want := f.ClearURL(), "/cache?sort=misses"; got != want {
		t.Errorf("ClearURL = %s, want %s", got, want)
	}
	if bad := form("sort=drop"); bad.url() != "/cache" {
		t.Errorf("unknown values should fall back to the defaults, got %s", bad.url())
	}
	long := form("q=" + url.QueryEscape(strings.Repeat("é", 300))).Q
	if len(long) > maxSearch || !utf8.ValidString(long) {
		t.Errorf("a long search should be cut between characters: %d bytes", len(long))
	}
}

func TestTableForm(t *testing.T) {
	form := func(query string) tableForm {
		return parseTableForm(httptest.NewRequestWithContext(t.Context(), "GET", "/mail?"+query, nil), "/mail", 30, mailPage.columns, runsFailed)
	}
	f := form("q=+otp+&sort=rate&runs=failed")
	if f.Q != "otp" || f.Sort != store.SortRate || f.Asc || f.Runs != "failed" {
		t.Fatalf("form = %+v", f)
	}
	for name, c := range map[string][2]string{
		"RangeURL":      {f.RangeURL(7), "/mail?q=otp&range=7d&runs=failed&sort=rate"},
		"RunsURL":       {f.RunsURL(""), "/mail?q=otp&sort=rate#runs"},
		"SearchURL":     {f.SearchURL("ses"), "/mail?q=ses&runs=failed&sort=rate#table"},
		"SortURL":       {f.SortURL(mailPage.columns[4]), "/mail?dir=asc&q=otp&runs=failed&sort=rate"}, // reversed
		"SortURL name":  {f.SortURL(mailPage.columns[0]), "/mail?q=otp&runs=failed&sort=name"},
		"unknown state": {form("sort=drop&runs=all").url(), "/mail"},
	} {
		if c[0] != c[1] {
			t.Errorf("%s = %s, want %s", name, c[0], c[1])
		}
	}
}

func TestFailureRateChart(t *testing.T) {
	trend := days(4, func(i int) (int64, int64) {
		return [][2]int64{{990, 10}, {0, 0}, {5, 0}, {1, 2}}[i][0], [][2]int64{{990, 10}, {0, 0}, {5, 0}, {1, 2}}[i][1]
	})
	c := newFailureRateChart("Rate", trend, dayScale, "Attempts", "Nothing sent")
	for i, want := range []string{"1% failed: 10 of 1000", "Nothing sent", "0% failed: 0 of 5", "66.7% failed: 2 of 3"} {
		if !strings.HasSuffix(c.Bars[i].Tip, want) {
			t.Errorf("day %d tip = %q, want %q", i, c.Bars[i].Tip, want)
		}
	}
	if len(c.Lines) != 1 || strings.Count(c.Lines[0].Path, "M") != 2 {
		t.Errorf("want one line with a gap where nothing was sent: %+v", c.Lines)
	}
	if v := c.Rows[3].Values; v[0] != 2 || v[1] != 3 || !strings.HasSuffix(c.Ticks[1].Label, "%") {
		t.Errorf("row = %v, tick = %q", v, c.Ticks[1].Label)
	}
	if none := newFailureRateChart("Rate", days(3, func(int) (int64, int64) { return 5, 0 }), dayScale, "Attempts", "Nothing sent"); none.Empty {
		t.Error("days without failures aren't days without deliveries")
	}
}

func TestPairCharts(t *testing.T) {
	charts := newScaledPairCharts("Mail", days(7, func(i int) (int64, int64) { return 1000, int64(i % 2) }), "Sent", "Failed", dayScale)
	if top := charts[1].Ticks[len(charts[1].Ticks)-1].Label; top != "1" {
		t.Errorf("failures should have their own scale, top tick is %s", top)
	}
	if c := charts[1].Bars[1].Segments[0].Class; c != "series-2" || charts[1].Series[0].Class != "series-2" {
		t.Errorf("failures keep the failure color, got %s", c)
	}
	if charts[0].Bars[0].Segments[0].Class == "series-2" {
		t.Error("the first chart should keep its own color")
	}
}

func TestHitRateChart(t *testing.T) {
	c := newHitRateChart("Hit rate", []store.DayCount{{Errors: 2, QueueFailures: 1}, {}, {Errors: 5}, {QueueFailures: 5}})
	for i, want := range []string{"67% hits", "No reads", "100% hits", "0% hits"} {
		if !strings.HasSuffix(c.Bars[i].Tip, want) {
			t.Errorf("day %d tip = %q, want %q", i, c.Bars[i].Tip, want)
		}
	}
	if !strings.HasSuffix(c.Ticks[0].Label, "%") {
		t.Errorf("ticks should be percentages, got %q", c.Ticks[0].Label)
	}
}

func TestDurationTexts(t *testing.T) {
	for ms, want := range map[int64]string{0: "0 ms", 1200: "1.2 s", 125_000: "2 min 5 s", 180_000: "3 min", 610_000: "10 min 10 s", 3_780_000: "1 h 3 min", 7_200_000: "2 h"} {
		if got := durationText(ms); got != want {
			t.Errorf("durationText(%d) = %q, want %q", ms, got, want)
		}
	}
	for s, want := range map[int64]string{90: "1 min 30 s", 86_400: "24 h", 2 * 86_400: "2 days", 12*86_400 + 5: "12 days"} {
		if got := uptimeText(s); got != want {
			t.Errorf("uptimeText(%d) = %q, want %q", s, got, want)
		}
	}
}
