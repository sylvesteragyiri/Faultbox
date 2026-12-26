package dashboard

import (
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestNewTimeSplit(t *testing.T) {
	t.Parallel()
	n := func(v int64) *int64 { return &v }
	if newTimeSplit(nil, 10) != nil {
		t.Error("no breakdown must stay none")
	}
	s := newTimeSplit(&store.TimeBreakdown{Queries: n(3), QueryUs: n(250), Calls: n(5), CallUs: n(500_000), Parts: []store.BreakdownPart{
		{Kind: store.PartQuery, Times: 2, Us: 200}, {Kind: store.PartCall, Times: 2, Us: 900_000},
	}}, 1000)
	if s.Own != 499_750 || s.MoreQueries != 1 || s.MoreQueryUs != 50 || s.MoreCalls != 3 || !s.Overlap || s.CallW != 50 || s.QueryW+s.CallW+s.OwnW != 100 {
		t.Errorf("split = %+v", s)
	}
	// The duration is rounded down, so the parts can add up to more; and a
	// request of 0 ms has no bar.
	if s = newTimeSplit(&store.TimeBreakdown{Queries: n(1), QueryUs: n(1400), Calls: n(1), CallUs: n(1000)}, 2); s.Own != 0 || s.OwnW > 0.1 {
		t.Errorf("over = %+v", s)
	}
	if s = newTimeSplit(&store.TimeBreakdown{}, 0); s.Own != 0 || s.OwnW != 0 || s.MoreQueries != 0 {
		t.Errorf("empty = %+v", s)
	}
	for action, want := range map[string]string{`App\Http\Controllers\A@show`: "A::show", "Closure": "Closure", "": ""} {
		if got := (&timeSplit{TimeBreakdown: store.TimeBreakdown{Action: action}}).ActionName(); got != want {
			t.Errorf("%q = %q", action, got)
		}
	}
}
