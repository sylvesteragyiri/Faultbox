package dashboard

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// The pages of one example request and one job run: what it spent its time
// on. Both show the same table (partials/breakdown.html).

// timeSplit is a breakdown ready to show. Times are in microseconds.
type timeSplit struct {
	store.TimeBreakdown
	Total      int64 // of the request or run
	QueryParts []store.BreakdownPart
	CallParts  []store.BreakdownPart
	// Own is what the queries and calls leave.
	Own int64
	// Widths of the bar's three segments, out of 100, and where they start.
	QueryW, CallX, CallW, OwnX, OwnW float64
	// How many queries, and calls, aren't listed.
	MoreQueries, MoreCalls int64
	MoreQueryUs            int64
	// Overlap is set when calls ran at the same time, so that the listed
	// ones add up to more than they took.
	Overlap bool
}

// newTimeSplit splits a duration into a breakdown's parts.
func newTimeSplit(b *store.TimeBreakdown, durationMs int64) *timeSplit {
	if b == nil {
		return nil
	}
	s := &timeSplit{TimeBreakdown: *b, Total: durationMs * 1000}
	var queries, calls, callUs int64
	for _, p := range b.Parts {
		if p.Kind == store.PartQuery {
			s.QueryParts = append(s.QueryParts, p)
			queries += p.Times
			s.MoreQueryUs -= p.Us
		} else {
			s.CallParts = append(s.CallParts, p)
			calls += p.Times
			callUs += p.Us
		}
	}
	var queryUs, spentUs int64
	if b.Queries != nil && b.QueryUs != nil {
		queryUs = *b.QueryUs
		s.MoreQueries, s.MoreQueryUs = max(0, *b.Queries-queries), max(0, s.MoreQueryUs+queryUs)
	}
	if b.Calls != nil && b.CallUs != nil {
		spentUs = *b.CallUs
		s.MoreCalls = max(0, *b.Calls-calls)
		s.Overlap = callUs > spentUs+spentUs/20 // more than rounding
	}
	s.Own = max(0, s.Total-queryUs-spentUs)
	// The duration is rounded down to a millisecond, so the parts of a very
	// short one can add up to a little more.
	if all := float64(max(s.Total, queryUs+spentUs)); all > 0 {
		s.QueryW = round1(100 * float64(queryUs) / all)
		s.CallX, s.CallW = s.QueryW, round1(100*float64(spentUs)/all)
		s.OwnX = round1(s.CallX + s.CallW)
		s.OwnW = round1(100 - s.OwnX)
	}
	return s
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
