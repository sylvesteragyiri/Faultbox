package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// A seeded database must show what the pages can: failed requests that link
// to their issue, and failed job runs to their failed job, with a breakdown.
func TestSeededFailuresLinkToTheirIssues(t *testing.T) { // not parallel: run changes the shared projects
	for _, is := range issues() {
		if is.route != "" && (querySourceSpec{kind: store.QueryInRequest, name: is.route}).perHourOf(is.project) == 0 {
			t.Errorf("no such route: %s", is.route)
		}
	}
	ctx, path := t.Context(), filepath.Join(t.TempDir(), "seed.db")
	if err := run(ctx, path, "../../tests/fixtures/laravel", options{events: 300, days: 1, scale: 0.3, telemetry: true}); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var linked int
	for _, is := range issues() {
		method, route, ok := strings.Cut(is.route, " ")
		if !ok {
			continue
		}
		page, err := st.RequestSamples(ctx, store.RequestSampleFilter{RequestRoute: store.RequestRoute{Method: method, Route: route},
			Window: store.RequestWindow{Days: 2}, Kind: store.RequestFailed, PerPage: 100})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range page.Samples {
			if _, b, err := st.RequestExample(ctx, s.ID); err != nil || b == nil {
				t.Fatalf("%s: breakdown %v, %v", is.route, b, err)
			}
			if s.IssueID != 0 {
				linked++
			}
		}
	}
	runs, err := st.ListJobRuns(ctx, store.JobRunFilter{PerPage: 100, Outcome: store.JobFailed})
	if err != nil {
		t.Fatal(err)
	}
	var jobs int
	for _, r := range runs.Runs {
		if r.IssueID != 0 && r.HasBreakdown {
			jobs++
		}
	}
	if linked == 0 || jobs == 0 {
		t.Errorf("%d requests and %d job runs link to an issue", linked, jobs)
	}
}
