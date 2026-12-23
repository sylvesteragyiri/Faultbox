package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestRequestDurationChartBreaksWhereThereWereNoRequests(t *testing.T) {
	t.Parallel()
	point := func(n, ms int64) store.RequestPoint {
		p := store.RequestPoint{At: time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)}
		p.OK, p.TotalMs, p.MaxMs = n, n*ms, ms
		p.D[3] = n
		return p
	}
	c := newRequestDurationChart("Duration", []store.RequestPoint{point(1, 100), point(2, 60), point(0, 0), point(1, 80)}, dayScale)
	if len(c.Lines) != 2 || c.Empty {
		t.Fatalf("lines = %+v", c.Lines)
	}
	avg := c.Lines[0]
	if strings.Count(avg.Path, "M") != 2 || strings.Count(avg.Path, "L") != 1 {
		t.Errorf("path = %q", avg.Path)
	}
	if len(avg.Dots) != 1 || avg.Dots[0][0] != c.Bars[3].HitX+c.Bars[3].HitW/2 {
		t.Errorf("only the point on its own needs a dot: %v", avg.Dots)
	}
	if c.Bars[2].Tip != "Mon 14 Dec · No requests" || len(c.Rows[0].Values) != 2 || c.Rows[0].Values[1] != 100 {
		t.Errorf("tip %q, row %+v", c.Bars[2].Tip, c.Rows[0])
	}
	if empty := newRequestDurationChart("Duration", []store.RequestPoint{point(0, 0)}, dayScale); !empty.Empty || empty.Lines[0].Path != "" {
		t.Errorf("empty chart = %+v", empty)
	}
}
