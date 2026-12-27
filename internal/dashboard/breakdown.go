package dashboard

import (
	"cmp"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// The pages of one example request and one job run: what it spent its time
// on. Both show the same timeline (partials/breakdown.html).

// timeSplit is a breakdown ready to show. Times are in microseconds.
type timeSplit struct {
	store.TimeBreakdown
	Total int64 // of the request or run
	// Own is what the queries and calls leave.
	Own   int64
	Steps []timeStep // the listed queries and calls, then the rest
	Ticks []timeTick // of the timeline's ruler, from 0
	End   int64      // the time at the ruler's end
	// Overlap is set when calls ran at the same time, so that the listed
	// ones add up to more than they took.
	Overlap bool
	// Ordered is set when the steps are in the order they first started.
	// Otherwise the slowest queries come first, then the slowest calls.
	Ordered bool
}

// partOwn is the kind of the step that is left; see also store.PartQuery.
const partOwn = "own"

// timeStep is one block of the timeline. Blocks follow each other: repeats
// are one block, and the app's own code between them is the last one.
type timeStep struct {
	store.BreakdownPart       // only Kind and Us are set for the two below
	More                int64 // queries or calls that aren't listed, together
	Unknown             bool  // their time isn't known
	// The block's start, width and end, as a percentage of the timeline. A
	// very short one is drawn wider than it is, past its end.
	X, W, EndX float64
}

type timeTick struct {
	X  float64
	Us int64
}

// minStepWidth keeps the shortest steps visible.
const minStepWidth = 0.6

// newTimeSplit lays a breakdown's parts out over a duration.
func newTimeSplit(b *store.TimeBreakdown, durationMs int64) *timeSplit {
	if b == nil {
		return nil
	}
	s := &timeSplit{TimeBreakdown: *b, Total: durationMs * 1000}
	var queries, calls, moreQ, moreC []timeStep
	var moreQueries, moreCalls, queryUs, callUs int64
	if b.Queries != nil && b.QueryUs != nil {
		moreQueries, queryUs = *b.Queries, *b.QueryUs
	}
	if b.Calls != nil && b.CallUs != nil {
		moreCalls, callUs = *b.Calls, *b.CallUs
	}
	moreQueryUs, moreCallUs := queryUs, callUs
	s.Ordered = len(b.Parts) > 0
	for _, p := range b.Parts {
		s.Ordered = s.Ordered && p.StartUs != nil
		if p.Kind == store.PartQuery {
			queries = append(queries, timeStep{BreakdownPart: p})
			moreQueries, moreQueryUs = moreQueries-p.Times, moreQueryUs-p.Us
		} else {
			calls = append(calls, timeStep{BreakdownPart: p})
			moreCalls, moreCallUs = moreCalls-p.Times, moreCallUs-p.Us
		}
	}
	s.Overlap = moreCallUs < -callUs/20 // more than rounding
	if moreQueries > 0 {
		moreQ = append(moreQ, timeStep{BreakdownPart: store.BreakdownPart{Kind: store.PartQuery, Us: max(0, moreQueryUs)}, More: moreQueries})
	}
	if moreCalls > 0 {
		moreC = append(moreC, timeStep{BreakdownPart: store.BreakdownPart{Kind: store.PartCall, Us: max(0, moreCallUs)}, More: moreCalls, Unknown: moreCallUs <= 0})
	}
	s.Own = max(0, s.Total-queryUs-callUs)

	// The duration is rounded down to a millisecond, so the parts of a very
	// short one can add up to a little more.
	s.End = max(s.Total, queryUs+callUs)
	if s.Ordered {
		s.Steps = slices.Concat(queries, calls)
		slices.SortStableFunc(s.Steps, func(x, y timeStep) int { return cmp.Compare(*x.StartUs, *y.StartUs) })
		s.Steps = slices.Concat(s.Steps, moreQ, moreC) // when these started isn't known
	} else {
		s.Steps = slices.Concat(queries, moreQ, calls, moreC)
	}
	s.Steps = append(s.Steps, timeStep{BreakdownPart: store.BreakdownPart{Kind: partOwn, Us: s.Own}})
	s.place(map[string]int64{store.PartQuery: queryUs, store.PartCall: callUs, partOwn: s.Own})
	if s.End > 0 {
		for step, us := tickStep(s.End), int64(0); us == 0 || us*100 <= s.End*85; us += step { // the end has its own label
			s.Ticks = append(s.Ticks, timeTick{X: s.percent(us), Us: us})
		}
	}
	return s
}

// place gives each step its block, one after the other. left is the time of
// each kind that is still to be placed: once calls that ran at the same time
// have used it up, the next ones share its end.
func (s *timeSplit) place(left map[string]int64) {
	if s.End == 0 {
		return
	}
	total := maps.Clone(left)
	var (
		at     int64     // the end of the blocks so far
		call   *timeStep // the last call, if it ran once and its start is known
		callAt int64     // where its block starts
	)
	for i := range s.Steps {
		step := &s.Steps[i]
		us := min(step.Us, left[step.Kind])
		start, end := at, at+us
		if us < step.Us {
			start = max(0, end-min(step.Us, total[step.Kind]))
		}
		if s.Ordered && step.Kind == store.PartCall && step.Times == 1 {
			if call != nil && *step.StartUs < *call.StartUs+call.Us { // started during the last one
				start = min(at, callAt+*step.StartUs-*call.StartUs)
				end = start + step.Us
			}
			call, callAt = step, start
		}
		if step.Us > 0 {
			step.X, step.EndX = s.percent(start), s.percent(end)
			step.W = round1(max(minStepWidth, step.EndX-step.X))
			step.X = round1(min(step.X, 100-step.W))
		}
		left[step.Kind] -= min(left[step.Kind], max(0, end-at))
		at = max(at, end)
	}
}

// percent is a time's place on the timeline. Times are rounded, so a block
// could end just past it.
func (s *timeSplit) percent(us int64) float64 {
	return min(100, round1(100*float64(us)/float64(s.End)))
}

// tickStep is a round time that divides a timeline into at most five.
func tickStep(us int64) int64 {
	unit := int64(1)
	if minute := int64(60_000_000); us > 100*60*minute {
		unit = 60 * minute
	} else if us > 100*minute/60 {
		unit = minute
	}
	for ; ; unit *= 10 {
		for _, n := range []int64{1, 2, 5} {
			if us <= 5*n*unit {
				return n * unit
			}
		}
	}
}

// ActionName is the controller and method without its namespace, as PHP
// writes it: InvoiceController::show.
func (s *timeSplit) ActionName() string {
	class, method, ok := strings.Cut(s.Action, "@")
	if class = classShort(class); ok {
		return class + "::" + method
	}
	return class
}

// pathID reads the {id} of a detail page, or 0.
func pathID(r *http.Request) int64 {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		return 0
	}
	return id
}

func (h *Handler) requestExample(w http.ResponseWriter, r *http.Request) {
	sample, breakdown, err := h.store.RequestExample(r.Context(), pathID(r))
	if errors.Is(err, store.ErrNotFound) {
		h.notFound(w, r)
		return
	}
	if err != nil {
		h.serverError(w, err)
		return
	}
	project, err := h.store.Project(r.Context(), sample.ProjectID)
	if err != nil {
		h.serverError(w, err)
		return
	}
	title := strings.TrimSpace(sample.Method + " " + sample.Route)
	h.render(w, http.StatusOK, "request_example", "", h.newPage(r, title, "requests", map[string]any{
		"Request":  sample,
		"Title":    title,
		"Project":  project,
		"Split":    newTimeSplit(breakdown, sample.DurationMs),
		"RouteURL": requestForm{Route: store.RequestRoute{Method: sample.Method, Route: sample.Route}, Range: requestRanges[len(requestRanges)-1]}.url(),
	}))
}

func (h *Handler) jobRunPage(w http.ResponseWriter, r *http.Request) {
	run, breakdown, err := h.store.JobRun(r.Context(), pathID(r))
	if errors.Is(err, store.ErrNotFound) {
		h.notFound(w, r)
		return
	}
	if err != nil {
		h.serverError(w, err)
		return
	}
	project, err := h.store.Project(r.Context(), run.ProjectID)
	if err != nil {
		h.serverError(w, err)
		return
	}
	h.render(w, http.StatusOK, "job_run", "", h.newPage(r, classShort(run.JobName), "jobs", map[string]any{
		"Run":     run,
		"Project": project,
		"Split":   newTimeSplit(breakdown, run.DurationMs),
		"JobURL":  jobRunForm{Days: 30, View: jobsViewAttempts, Job: run.JobName}.url(),
	}))
}
