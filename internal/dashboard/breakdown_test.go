package dashboard

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestNewTimeSplit(t *testing.T) {
	t.Parallel()
	n := func(v int64) *int64 { return &v }
	if newTimeSplit(nil, 10) != nil {
		t.Error("no breakdown must stay none")
	}
	query, call := func(times, us int64) store.BreakdownPart {
		return store.BreakdownPart{Kind: store.PartQuery, Times: times, Us: us}
	}, func(times, us int64) store.BreakdownPart {
		return store.BreakdownPart{Kind: store.PartCall, Times: times, Us: us}
	}
	at := func(start int64, p store.BreakdownPart) store.BreakdownPart {
		p.StartUs = &start
		return p
	}
	// blocks gives each step's kind, how many it stands for, and its place.
	blocks := func(s *timeSplit) string {
		var out []string
		for _, b := range s.Steps {
			out = append(out, fmt.Sprintf("%s+%d %g-%g", b.Kind, b.More, b.X, b.EndX))
			if b.X < 0 || b.X+b.W > 100.01 || (b.Us > 0 && b.W < minStepWidth) {
				t.Errorf("block out of place: %+v", b)
			}
		}
		return strings.Join(out, ", ")
	}
	for name, c := range map[string]struct {
		b    store.TimeBreakdown
		ms   int64
		want string
		own  int64
	}{
		"each step starts where the one before it ended": {store.TimeBreakdown{Queries: n(4), QueryUs: n(300_000), Calls: n(3), CallUs: n(500_000),
			Parts: []store.BreakdownPart{query(2, 200_000), query(1, 50_000), call(1, 300_000), call(1, 100_000)}}, 1000,
			"query+0 0-20, query+0 20-25, query+1 25-30, call+0 30-60, call+0 60-70, call+1 70-80, own+0 80-100", 200_000},
		"calls at the same time overlap": {store.TimeBreakdown{Queries: n(0), QueryUs: n(0), Calls: n(5), CallUs: n(500_000),
			Parts: []store.BreakdownPart{call(1, 400_000), call(1, 300_000), call(2, 700_000)}}, 1000,
			"call+0 0-40, call+0 20-50, call+0 0-50, call+1 0-0, own+0 50-100", 500_000},
		"in the order they started": {store.TimeBreakdown{Queries: n(4), QueryUs: n(300_000), Calls: n(2), CallUs: n(500_000),
			Parts: []store.BreakdownPart{at(600_000, query(2, 200_000)), at(0, query(1, 50_000)), at(60_000, call(1, 400_000)), at(500_000, call(1, 100_000))}}, 1000,
			"query+0 0-5, call+0 5-45, call+0 45-55, query+0 55-75, query+1 75-80, own+0 80-100", 200_000},
		"calls of a pool start together and overlap": {store.TimeBreakdown{Queries: n(1), QueryUs: n(100_000), Calls: n(3), CallUs: n(400_000),
			Parts: []store.BreakdownPart{at(0, query(1, 100_000)), at(150_000, call(1, 400_000)), at(150_000, call(1, 300_000)), at(200_000, call(1, 200_000))}}, 1000,
			"query+0 0-10, call+0 10-50, call+0 10-40, call+0 15-35, own+0 50-100", 500_000},
		"repeats at the same time overlap": {store.TimeBreakdown{Queries: n(1), QueryUs: n(100_000), Calls: n(5), CallUs: n(400_000),
			Parts: []store.BreakdownPart{at(0, query(1, 100_000)), at(150_000, call(1, 300_000)), at(150_000, call(4, 900_000))}}, 1000,
			"query+0 0-10, call+0 10-40, call+0 10-50, own+0 50-100", 500_000},
		"one start missing": {store.TimeBreakdown{Queries: n(2), QueryUs: n(300_000), Parts: []store.BreakdownPart{at(500_000, query(1, 200_000)), query(1, 100_000)}}, 1000,
			"query+0 0-20, query+0 20-30, own+0 30-100", 700_000},
		"the shortest steps stay visible": {store.TimeBreakdown{Queries: n(1), QueryUs: n(10), Parts: []store.BreakdownPart{query(1, 10)}}, 1000,
			"query+0 0-0, own+0 0-100", 999_990},
		// The duration is rounded down, so the parts can add up to more.
		"nothing is left": {store.TimeBreakdown{Queries: n(1), QueryUs: n(1500), Calls: n(1), CallUs: n(1500), Parts: []store.BreakdownPart{query(1, 1500), call(1, 1500)}}, 2,
			"query+0 0-50, call+0 50-100, own+0 0-0", 0},
		"0 ms": {store.TimeBreakdown{}, 0, "own+0 0-0", 0},
	} {
		s := newTimeSplit(&c.b, c.ms)
		if got := blocks(s); got != c.want || s.Own != c.own || s.Overlap != strings.Contains(name, "overlap") || s.Ordered != (len(c.b.Parts) > 0 && c.b.Parts[len(c.b.Parts)-1].StartUs != nil) {
			t.Errorf("%s: %s, own %d, overlap %v", name, got, s.Own, s.Overlap)
		}
	}
	for us, want := range map[int64]string{0: "[]", 3: "[0 1 2]", 754_000: "[0 200000 400000 600000]", 1_300_000: "[0 500000 1000000]",
		90_000_000: "[0 20000000 40000000 60000000]", 600_000_000: "[0 120000000 240000000 360000000 480000000]"} {
		var got []int64
		for _, tick := range newTimeSplit(&store.TimeBreakdown{Queries: n(1), QueryUs: &us}, 0).Ticks {
			got = append(got, tick.Us)
		}
		if fmt.Sprint(got) != want {
			t.Errorf("ticks up to %d µs = %v", us, got)
		}
	}
	for action, want := range map[string]string{`App\Http\Controllers\A@show`: "A::show", "Closure": "Closure", "": ""} {
		if got := (&timeSplit{TimeBreakdown: store.TimeBreakdown{Action: action}}).ActionName(); got != want {
			t.Errorf("%q = %q", action, got)
		}
	}
}
