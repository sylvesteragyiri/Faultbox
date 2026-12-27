package main

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Seeded breakdowns must pass the API's validation, fit in the time they
// split, and be linked to from slow queries and calls.
func TestSeededBreakdownsAreValid(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: deterministic demo data, not security
	now := time.Now().UTC()
	for pi, p := range projects {
		spec := telemetryFor[pi]
		spec.outgoing, spec.requests = outgoingFor[pi], requestsFor[pi]
		for name, w := range worksFor[pi] {
			if (querySourceSpec{kind: store.QueryInRequest, name: name}).perHourOf(pi) == 0 && (querySourceSpec{kind: store.QueryInJob, name: name}).perHourOf(pi) == 0 {
				t.Errorf("%s: no such route or job: %s", p.name, name)
			}
			for _, c := range w.calls {
				found := false
				for _, o := range outgoingFor[pi] {
					found = found || o.host == c.host
				}
				if !found {
					t.Errorf("%s: %s calls an unknown host %s", p.name, name, c.host)
				}
			}
		}
		ids := map[string]bool{}
		var queries, calls, requests, jobs int
		for ago := range 24 {
			hour := now.Add(-time.Duration(ago+2) * time.Hour).Truncate(time.Hour)
			b := spec.batch(rng, p, hour, now, 24*time.Hour, 1)
			addQueries(b, pi, queriesFor[pi], rng, hour, now, 1)
			addBreakdowns(b, pi, rng)
			if _, err := ingest.ValidateTelemetry(b, p.envs, hour.Add(2*time.Hour)); err != nil {
				t.Fatalf("%s: %v", p.name, err)
			}
			check := func(id string, ms int64, d *store.TimeBreakdown) {
				if ids[id] = true; *d.QueryUs+*d.CallUs > ms*1000 {
					t.Fatalf("%s: parts of %d and %d µs in %d ms", p.name, *d.QueryUs, *d.CallUs, ms)
				}
				for _, part := range d.Parts {
					if part.StartUs == nil || *part.StartUs+part.Us > ms*1000 {
						t.Fatalf("%s: a part outside its %d ms: %+v", p.name, ms, part)
					}
				}
			}
			for _, s := range b.RequestSamples {
				check(s.CorrelationID, *s.DurationMs, s.Breakdown)
				requests++
			}
			for _, j := range b.Jobs {
				if j.Breakdown != nil {
					check(j.ID, *j.DurationMs, j.Breakdown)
					jobs++
				}
			}
			for _, s := range b.QuerySamples {
				if ids[s.CorrelationID] {
					queries++
				}
			}
			for _, s := range b.OutgoingSamples {
				if ids[s.CorrelationID] {
					calls++
				}
			}
		}
		if requests == 0 || jobs == 0 || queries+calls == 0 {
			t.Errorf("%s: %d requests, %d job runs, %d linked queries, %d linked calls", p.name, requests, jobs, queries, calls)
		}
	}
}
