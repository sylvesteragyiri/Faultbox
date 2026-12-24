package dashboard

import (
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestOctaneForm(t *testing.T) {
	form := func(query string) octaneForm {
		return parseOctaneForm(httptest.NewRequestWithContext(t.Context(), "GET", "/octane?"+query, nil))
	}
	f := form("range=7d&kind=streams&sort=memory")
	for got, want := range map[string]string{
		f.RangeURL(octaneRanges[0]):                     "/octane?kind=streams&sort=memory",
		f.KindURL(""):                                   "/octane?range=7d&sort=memory#runs",
		f.SortURL(octaneColumns[3]):                     "/octane?dir=asc&kind=streams&range=7d&sort=memory",
		f.SortURL(octaneColumns[1]):                     "/octane?kind=streams&range=7d", // the default
		form("range=2y&kind=drop&sort=last_hour").url(): "/octane",
	} {
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestOctaneCharts(t *testing.T) {
	start := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	trend := []store.OctaneStep{
		{OctaneTotals: store.OctaneTotals{Reports: 1, Busy: 3, Workers: 6, Stuck: 2, MaxMemory: 48 << 20}},
		{}, // nothing reported
		{OctaneTotals: store.OctaneTotals{Reports: 1, Busy: 6, Workers: 6, Saturated: 4, Crashes: 1, MaxMemory: 96 << 20}},
	}
	for i := range trend {
		trend[i].At = start.Add(time.Duration(i) * time.Hour)
	}
	busy, stuck, memory := newOctaneCharts(" per hour", trend, hourScale)
	for i, want := range []string{"Mon 09:00 UTC · 3 of 6 busy on one host", "Mon 10:00 UTC · No reports", "Mon 11:00 UTC · 6 of 6 busy on one host · every worker busy for 4 min"} {
		if busy.Bars[i].Tip != want {
			t.Errorf("tip %d = %q, want %q", i, busy.Bars[i].Tip, want)
		}
	}
	if a, b := busy.Bars[0].Segments[0].Class, busy.Bars[2].Segments[0].Class; a != "status-success" || b != "status-client" {
		t.Errorf("a step with every worker busy should stand out: %s, %s", a, b)
	}
	// Nothing is stacked under the second one, so it stands on the axis too:
	// a 6 of 6 fills the plot.
	if d := busy.Bars[2].Segments[0].Path; !strings.Contains(d, " "+strconv.FormatFloat(busy.PlotBottom, 'f', -1, 64)+"v") {
		t.Errorf("the column should start at %v: %s", busy.PlotBottom, d)
	}
	if v := busy.Rows[2].Values; len(busy.Series) != 3 || !slices.Equal(v, []int64{6, 6, 4}) {
		t.Errorf("busy row = %v", v)
	}
	if !slices.Equal(stuck.Rows[0].Values, []int64{2, 0}) || !slices.Equal(stuck.Rows[2].Values, []int64{0, 1}) {
		t.Errorf("stuck rows = %v", stuck.Rows)
	}
	if len(memory.Lines) != 1 || strings.Count(memory.Lines[0].Path, "M") != 2 || memory.Rows[2].Values[0] != 96 {
		t.Errorf("want one memory line with a gap: %+v", memory.Lines)
	}
	if !strings.HasSuffix(memory.Bars[0].Tip, "48.0 MiB") || !strings.HasSuffix(memory.Bars[1].Tip, "No reports") || !strings.HasSuffix(memory.Ticks[1].Label, " MiB") {
		t.Errorf("memory tips = %q, %q, tick %q", memory.Bars[0].Tip, memory.Bars[1].Tip, memory.Ticks[1].Label)
	}
}
