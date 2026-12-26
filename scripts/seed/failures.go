package main

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// failure is a seeded error, told again as the request or job run it
// happened in, so that the two link to each other.
type failure struct {
	project   int
	env       string
	at        time.Time
	route     string // of a request, as in requestsFor
	id        string // the request's correlation ID, or the job's ID
	job       string
	queue     string
	conn      string
	attempt   int
	willRetry bool
}

// failureOf reads a payload's request or job. It reports false for errors
// that have neither in the demo data.
func failureOf(is *issue, m payload, at time.Time) (failure, bool) {
	f := failure{project: is.project, env: fmt.Sprint(m["environment"]), at: at, route: is.route}
	if f.route != "" {
		f.id = fmt.Sprint(m["correlation_id"])
		return f, true
	}
	job, ok := m["job"].(payload)
	if !ok {
		return f, false
	}
	f.id, f.job, f.queue, f.conn = fmt.Sprint(job["id"]), fmt.Sprint(job["name"]), fmt.Sprint(job["queue"]), fmt.Sprint(job["connection"])
	switch n := job["attempts"].(type) { // from the fixture's JSON, or set for this event
	case float64:
		f.attempt = int(n)
	case int:
		f.attempt = n
	}
	f.willRetry = job["kind"] == "attempt"
	return f, f.attempt > 0
}

// addFailures adds the requests and job runs of one hour's failures to its
// batch, counted like any other. They come first, so that the daily caps on
// examples and breakdowns keep them.
func addFailures(b *ingest.TelemetryBatch, pi int, rng *rand.Rand, hour time.Time, failures []failure) {
	around := func(ms float64) int64 { return max(1, int64(ms*math.Exp(rng.NormFloat64()*0.4))) }
	var (
		samples []ingest.RequestSample
		jobs    []ingest.JobItem
	)
	for _, f := range failures {
		if f.project != pi || f.env != b.Environment || !f.at.Truncate(time.Hour).Equal(hour) {
			continue // a batch has one environment
		}
		at := f.at.Format(time.RFC3339Nano)
		if f.job != "" {
			for _, j := range telemetryFor[pi].jobs {
				if j.job != f.job {
					continue
				}
				ms, outcome := around(j.durationMs/2), store.JobFailed
				if f.willRetry {
					outcome = store.JobReleased
				}
				jobs = append(jobs, ingest.JobItem{
					ID: newUUID(), JobID: f.id, Attempt: f.attempt, Job: f.job, Kind: j.kind, Queue: f.queue, Connection: f.conn, Outcome: outcome,
					DurationMs: &ms, StartedAt: f.at.Add(-time.Duration(ms) * time.Millisecond).Format(time.RFC3339Nano),
				})
			}
			continue
		}
		for _, r := range requestsFor[pi] {
			if r.route != f.route {
				continue
			}
			ms := around(r.durationMs)
			method, route, _ := strings.Cut(f.route, " ")
			samples = append(samples, ingest.RequestSample{
				Timestamp: at, Method: method, Route: route, Status: 500, Kind: store.RequestFailed, DurationMs: &ms, CorrelationID: f.id,
			})
			for i := range b.Requests {
				if b.Requests[i].Method == method && b.Requests[i].Route == route {
					countRequest(&b.Requests[i].RequestCounts, 500, ms)
				}
			}
			minute := f.at.Truncate(time.Minute).Format(time.RFC3339Nano)
			for i := range b.RequestMinutes {
				if b.RequestMinutes[i].Timestamp == minute {
					countRequest(&b.RequestMinutes[i].RequestCounts, 500, ms)
				}
			}
		}
	}
	b.RequestSamples, b.Jobs = append(samples, b.RequestSamples...), append(jobs, b.Jobs...)
}
