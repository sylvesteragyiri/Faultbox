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
		return parseStatsForm(httptest.NewRequestWithContext(t.Context(), "GET", "/mail?"+query, nil), "/mail", 30, deliverySorts, runsFailed)
	}
	f := form("q=+otp+&sort=rate&runs=failed")
	if f.Q != "otp" || f.Sort != "rate" || f.Runs != "failed" {
		t.Fatalf("form = %+v", f)
	}
	if got, want := f.RangeURL(7), "/mail?q=otp&range=7d&runs=failed&sort=rate"; got != want {
		t.Errorf("RangeURL = %s, want %s", got, want)
	}
	if got, want := f.RunsURL(""), "/mail?q=otp&sort=rate#runs"; got != want {
		t.Errorf("RunsURL = %s, want %s", got, want)
	}
	if got, want := f.ClearURL(), "/mail?runs=failed&sort=rate"; got != want {
		t.Errorf("ClearURL = %s, want %s", got, want)
	}
	if bad := form("sort=drop&runs=all"); bad.url() != "/mail" {
		t.Errorf("unknown values should fall back to the defaults, got %s", bad.url())
	}
	long := form("q=" + url.QueryEscape(strings.Repeat("é", 300))).Q
	if len(long) > maxSearch || !utf8.ValidString(long) {
		t.Errorf("a long search should be cut between characters: %d bytes", len(long))
	}
}

func TestPairCharts(t *testing.T) {
	charts := newPairCharts("Mail", days(7, func(i int) (int64, int64) { return 1000, int64(i % 2) }), "Sent", "Failed")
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
