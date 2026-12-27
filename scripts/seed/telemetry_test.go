package main

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
)

// Every seeded job run must pass the API's validation, and each dispatch's
// attempts must look like the SDK's: numbered from 1, one job UUID, a wait
// on the first attempt only, and a stop at the first success or last try.
func TestSeededJobRunsAreValid(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: deterministic demo data, not security
	now := time.Now().UTC()
	hour := now.Add(-3 * time.Hour).Truncate(time.Hour)
	for pi, spec := range telemetryFor {
		for _, j := range spec.jobs {
			for range 200 {
				runs := j.runs(rng, hour, now, 0.5) // a high failure rate exercises retries
				if len(runs) == 0 || len(runs) > max(1, j.tries) {
					t.Fatalf("%s: %d attempts for %d tries", j.job, len(runs), j.tries)
				}
				for i, r := range runs {
					if r.Attempt != i+1 || r.UUID != runs[0].UUID || (r.WaitMs != nil) != (i == 0) {
						t.Fatalf("%s attempt %d: %+v", j.job, i+1, r)
					}
					last := i == len(runs)-1
					switch {
					case r.Outcome == "succeeded" && !last:
						t.Fatalf("%s: an attempt after a success", j.job)
					case r.Outcome == "failed" && r.Attempt != j.tries:
						t.Fatalf("%s: failed before its last try", j.job)
					}
				}
				b := &ingest.TelemetryBatch{BatchID: newUUID(), Environment: "production", Jobs: runs}
				if _, err := ingest.ValidateTelemetry(b, projects[pi].envs, hour.Add(2*time.Hour)); err != nil {
					t.Fatalf("%s: %v", j.job, err)
				}
			}
		}
	}
}

// Seeded outgoing calls must pass the API's validation too: the buckets add
// up, and the samples match their outcome.
func TestSeededOutgoingCallsAreValid(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: deterministic demo data, not security
	now := time.Now().UTC()
	hour := now.Add(-time.Hour).Truncate(time.Hour) // overlaps the outage in progress
	for pi, hosts := range outgoingFor {
		for _, h := range hosts {
			h.perHour *= 20
			items, samples := h.outgoing(rng, hour, now, 1, 0.3)
			if len(items) == 0 || len(items) > 12 || len(samples) == 0 {
				t.Fatalf("%s: %d totals and %d samples", h.host, len(items), len(samples))
			}
			b := &ingest.TelemetryBatch{BatchID: newUUID(), Environment: "production", Outgoing: items, OutgoingSamples: samples}
			if _, err := ingest.ValidateTelemetry(b, projects[pi].envs, hour.Add(2*time.Hour)); err != nil {
				t.Fatalf("%s: %v", h.host, err)
			}
		}
	}
}

// Seeded requests too: the totals per route and minute agree, in a past hour
// and in the one still going.
func TestSeededRequestsAreValid(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: deterministic demo data, not security
	now := time.Now().UTC().Truncate(time.Hour).Add(20 * time.Minute)
	normal := func(_ string, r float64) float64 { return r }
	for pi, specs := range requestsFor {
		for _, hour := range []time.Time{now.Add(-5 * time.Hour).Truncate(time.Hour), now.Truncate(time.Hour)} {
			b := &ingest.TelemetryBatch{BatchID: newUUID(), Environment: "production"}
			addRequests(b, specs, rng, hour, now, 5, normal)
			valid, err := ingest.ValidateTelemetry(b, projects[pi].envs, hour.Add(2*time.Hour))
			if err != nil {
				t.Fatalf("%s: %v", projects[pi].name, err)
			}
			var routes, minutes int64
			for _, r := range valid.Requests {
				routes += r.Requests()
			}
			for _, m := range valid.RequestMinutes {
				minutes += m.Requests()
				if m.At.After(now) {
					t.Fatalf("requests in the future: %v", m.At)
				}
			}
			if routes == 0 || routes != minutes || len(valid.RequestSamples) == 0 {
				t.Errorf("%s: %d requests per route, %d per minute, %d examples", projects[pi].name, routes, minutes, len(valid.RequestSamples))
			}
		}
	}
	admin := &ingest.TelemetryBatch{BatchID: newUUID(), Environment: "production"}
	addRequests(admin, adminRequests(), rng, now.Add(-5*time.Hour).Truncate(time.Hour), now, 100, normal)
	if valid, err := ingest.ValidateTelemetry(admin, projects[0].envs, now); err != nil || len(valid.Requests) <= 100 {
		t.Errorf("the admin routes should fill more than two pages of 50: %d, %v", len(admin.Requests), err)
	}
	b := &ingest.TelemetryBatch{}
	addRequests(b, requestsFor[0], rng, now.Add(-100*time.Hour).Truncate(time.Hour), now, 1, normal)
	if len(b.Requests) == 0 || len(b.RequestMinutes) != 0 {
		t.Error("old hours keep their totals per route only")
	}
}

// Seeded queries too: the totals per statement, minute and source agree, in
// a past hour and in the one still going, and every app has an N+1 to find.
func TestSeededQueriesAreValid(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: deterministic demo data, not security
	now := time.Now().UTC().Truncate(time.Hour).Add(20 * time.Minute)
	for pi := range queriesFor {
		for _, s := range queriesFor[pi] {
			if s.perHourOf(pi) == 0 {
				t.Errorf("%s: no such route or job in the demo data", s.name)
			}
		}
		for _, hour := range []time.Time{now.Add(-5 * time.Hour).Truncate(time.Hour), now.Truncate(time.Hour)} {
			b := &ingest.TelemetryBatch{BatchID: newUUID(), Environment: "production"}
			addQueries(b, pi, rng, hour, now, 3)
			valid, err := ingest.ValidateTelemetry(b, projects[pi].envs, hour.Add(2*time.Hour))
			if err != nil {
				t.Fatalf("%s: %v", projects[pi].name, err)
			}
			var shapes, minutes, sources, repeated int64
			for i, q := range valid.Queries {
				shapes += q.Queries
				repeated += q.Repeated
				if q.SQL != b.Queries[i].SQL {
					t.Errorf("the server masks %q as %q", b.Queries[i].SQL, q.SQL)
				}
			}
			for _, m := range valid.QueryMinutes {
				minutes += m.Queries
				if m.At.After(now) {
					t.Fatalf("queries in the future: %v", m.At)
				}
			}
			for _, s := range valid.QuerySources {
				sources += s.Queries
			}
			if shapes == 0 || shapes != minutes || shapes != sources || repeated == 0 || len(valid.QuerySamples) == 0 {
				t.Errorf("%s: %d queries per statement, %d per minute, %d per source, %d repeated, %d examples",
					projects[pi].name, shapes, minutes, sources, repeated, len(valid.QuerySamples))
			}
		}
	}
}
