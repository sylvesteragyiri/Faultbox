package dashboard

import (
	"errors"
	"net/http"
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
	Steps []timeStep // the slowest queries, then the slowest calls, then the rest
	Ticks []timeTick // of the timeline's ruler, from 0
	End   int64      // the time at the ruler's end
	// Overlap is set when calls ran at the same time, so that the listed
	// ones add up to more than they took.
	Overlap bool
}

// partOwn is the kind of the step that is left; see also store.PartQuery.
const partOwn = "own"

// timeStep is one block of the timeline. Blocks follow each other: when each
// one started isn't known, only how long it took.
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
	var queries, calls []timeStep
	var moreQueries, moreCalls, queryUs, callUs int64
	if b.Queries != nil && b.QueryUs != nil {
		moreQueries, queryUs = *b.Queries, *b.QueryUs
	}
	if b.Calls != nil && b.CallUs != nil {
		moreCalls, callUs = *b.Calls, *b.CallUs
	}
	moreQueryUs, moreCallUs := queryUs, callUs
	for _, p := range b.Parts {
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
		queries = append(queries, timeStep{BreakdownPart: store.BreakdownPart{Kind: store.PartQuery, Us: max(0, moreQueryUs)}, More: moreQueries})
	}
	if moreCalls > 0 {
		calls = append(calls, timeStep{BreakdownPart: store.BreakdownPart{Kind: store.PartCall, Us: max(0, moreCallUs)}, More: moreCalls, Unknown: moreCallUs <= 0})
	}
	s.Own = max(0, s.Total-queryUs-callUs)

	// The duration is rounded down to a millisecond, so the parts of a very
	// short one can add up to a little more.
	s.End = max(s.Total, queryUs+callUs)
	s.place(queries, 0, queryUs)
	s.place(calls, queryUs, callUs)
	s.place([]timeStep{{BreakdownPart: store.BreakdownPart{Kind: partOwn, Us: s.Own}}}, queryUs+callUs, s.Own)
	if s.End > 0 {
		for step, us := tickStep(s.End), int64(0); us == 0 || us*100 <= s.End*85; us += step { // the end has its own label
			s.Ticks = append(s.Ticks, timeTick{X: s.percent(us), Us: us})
		}
	}
	return s
}

// place adds steps one after the other from a time on. They took no longer
// than total together, so those that ran at the same time share its end.
func (s *timeSplit) place(steps []timeStep, from, total int64) {
	at := int64(0)
	for _, step := range steps {
		if us := min(step.Us, total); us > 0 && s.End > 0 {
			start := min(at, total-us)
			at = start + us
			step.X, step.EndX = s.percent(from+start), s.percent(from+at)
			step.W = round1(max(minStepWidth, step.EndX-step.X))
			step.X = round1(min(step.X, 100-step.W))
		}
		s.Steps = append(s.Steps, step)
	}
}

func (s *timeSplit) percent(us int64) float64 { return round1(100 * float64(us) / float64(s.End)) }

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
