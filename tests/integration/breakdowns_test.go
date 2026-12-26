package integration

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func oneQuery(us int64) *store.TimeBreakdown {
	n, zero := int64(1), int64(0)
	return &store.TimeBreakdown{Queries: &n, QueryUs: &us, Calls: &zero, CallUs: &zero,
		Parts: []store.BreakdownPart{{Kind: store.PartQuery, Connection: "mysql", SQL: "select ?", Times: 1, Us: us, Origin: "app/A.php:1"}}}
}

func runWithBreakdown(job, outcome string, at time.Time) store.NewJobRun {
	return store.NewJobRun{UUID: testutil.NewEventID(), Attempt: 1, Environment: "production", JobName: job, Kind: "job",
		Outcome: outcome, DurationMs: 1500, StartedAt: at, Breakdown: oneQuery(9000)}
}

func TestBreakdownsAreStoredWithTheirRequestOrRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, db := openStoreWithDB(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	other, _ := testutil.NewProjectKey(t, st, "Other")
	at := time.Now().UTC().Add(-time.Minute)

	with, without := exampleRequest("/a", store.RequestSlow, at), exampleRequest("/b", store.RequestSlow, at)
	with.CorrelationID, with.Breakdown, without.CorrelationID = "req-1", oneQuery(5000), "req-2"
	run := runWithBreakdown(`App\Jobs\Sync`, store.JobSucceeded, at)
	call := func(id string) store.NewOutgoingSample {
		return store.NewOutgoingSample{Environment: "production", Method: "GET", Host: "api.example.com", Path: "/", Outcome: store.OutgoingTimedOut,
			DurationMs: 1000, Origin: "app/B.php:2", CorrelationID: id, At: at}
	}
	query := func(id string) store.NewQuerySample {
		return store.NewQuerySample{Environment: "production", Kind: store.QuerySlow, Connection: "mysql", SQL: "select ?", DurationUs: 5000, Times: 1, CorrelationID: id, At: at}
	}
	ingestCalls(t, st, shop.ID, store.TelemetryBatch{
		RequestSamples: []store.NewRequestSample{with, without}, Jobs: []store.NewJobRun{run},
		OutgoingSamples: []store.NewOutgoingSample{call("req-1"), call("req-2"), call(run.UUID), call("")},
		QuerySamples:    []store.NewQuerySample{query("req-1"), query(run.UUID)},
	})
	ingestCalls(t, st, other.ID, store.TelemetryBatch{OutgoingSamples: []store.NewOutgoingSample{call("req-1")}}) // the same ID in another app

	got, b, err := st.RequestExample(ctx, 1)
	if err != nil || got.Route != "/a" || got.ProjectID != shop.ID || b == nil || *b.QueryUs != 5000 || b.Parts[0].Origin != "app/A.php:1" {
		t.Fatalf("request = %+v, %+v, %v", got, b, err)
	}
	if _, b, err = st.RequestExample(ctx, 2); err != nil || b != nil {
		t.Fatalf("without a breakdown: %+v, %v", b, err)
	}
	r, b, err := st.JobRun(ctx, 1)
	if err != nil || r.UUID != run.UUID || !r.HasBreakdown || b == nil || *b.QueryUs != 9000 {
		t.Fatalf("run = %+v, %+v, %v", r, b, err)
	}
	for _, id := range []int64{0, 99} {
		if _, _, err := st.RequestExample(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("request %d: %v", id, err)
		}
		if _, _, err := st.JobRun(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("run %d: %v", id, err)
		}
	}

	page, err := st.OutgoingSamples(ctx, store.OutgoingSampleFilter{Window: store.OutgoingWindow{Days: 7}, Host: "api.example.com"})
	if err != nil || len(page.Samples) != 5 {
		t.Fatalf("calls: %+v, %v", page, err)
	}
	want := map[string]store.PartOf{"req-1": {RequestID: 1}, run.UUID: {JobRunID: 1}}
	for _, c := range page.Samples {
		expect := want[c.CorrelationID]
		if c.ProjectID == other.ID {
			expect = store.PartOf{}
		}
		if c.PartOf != expect || c.Origin != "app/B.php:2" {
			t.Errorf("call of %q in %d: %+v from %s", c.CorrelationID, c.ProjectID, c.PartOf, c.Origin)
		}
	}
	queries, err := st.QuerySamples(ctx, store.QuerySampleFilter{Shape: 1, Window: store.RequestWindow{Days: 7}})
	if err != nil || len(queries.Samples) != 2 {
		t.Fatalf("queries: %+v, %v", queries, err)
	}
	for _, q := range queries.Samples {
		if q.PartOf != want[q.CorrelationID] {
			t.Errorf("query of %q: %+v", q.CorrelationID, q.PartOf)
		}
	}

	// Both lookups use the small indexes that only hold rows with a breakdown.
	plan, err := st.ExplainOutgoingSamples(ctx, store.OutgoingSampleFilter{Window: store.OutgoingWindow{Days: 7}, Host: "api.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range []string{"idx_app_request_samples_breakdown", "idx_queue_job_runs_breakdown"} {
		if !strings.Contains(strings.Join(plan, "\n"), index) {
			t.Errorf("%s isn't used:\n%s", index, strings.Join(plan, "\n"))
		}
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM app_request_samples WHERE breakdown IS NULL`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d requests without a breakdown, %v", n, err)
	}
}

// A job that fails over and over keeps all its runs, but few breakdowns.
func TestJobBreakdownsAreCapped(t *testing.T) {
	t.Parallel()
	st, db := openStoreWithDB(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	noon := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)
	for range 2 { // the count carries over to the next batch
		var runs []store.NewJobRun
		for i := range store.JobBreakdownCap {
			at := noon.Add(time.Duration(i) * time.Second)
			runs = append(runs, runWithBreakdown(`App\Jobs\Broken`, store.JobReleased, at), runWithBreakdown(`App\Jobs\Broken`, store.JobSucceeded, at))
		}
		runs = append(runs, runWithBreakdown(`App\Jobs\Broken`, store.JobFailed, noon.Add(-24*time.Hour)))
		ingestCalls(t, st, shop.ID, store.TelemetryBatch{Jobs: runs})
	}
	var runs, failed, succeeded int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*), SUM(breakdown IS NOT NULL AND outcome != 'succeeded'), SUM(breakdown IS NOT NULL AND outcome = 'succeeded') FROM queue_job_runs`).
		Scan(&runs, &failed, &succeeded); err != nil {
		t.Fatal(err)
	}
	if runs != 4*store.JobBreakdownCap+2 || failed != store.JobBreakdownCap+2 || succeeded != store.JobBreakdownCap {
		t.Errorf("%d runs, %d failed and %d successful ones with a breakdown", runs, failed, succeeded)
	}
}
