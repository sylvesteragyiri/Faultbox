package main

import (
	"math"
	"math/rand/v2"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// outgoingSpec is one host an app calls: how often, how fast, and how its
// calls end when they don't succeed.
type outgoingSpec struct {
	host        string
	perHour     float64
	durationMs  float64 // typical
	failRate    float64 // 5xx, timeouts and failed connections
	clientRate  float64 // 4xx
	limitedRate float64 // 429
	calls       []string
}

// slowMs is the SDK's default FAULTBOX_OUTGOING_SLOW_MS.
const slowMs = 1000

// outgoingFor follows the order of projects.
var outgoingFor = [][]outgoingSpec{
	{ // Shop API: the SMS gateway is the one its incident hits, and it's failing again now.
		{host: "api.paystack.co", perHour: 90, durationMs: 420, failRate: 0.004, clientRate: 0.03, calls: []string{"POST /transaction/initialize", "GET /transaction/verify/*"}},
		{host: "smsc.hubtel.com", perHour: 45, durationMs: 650, failRate: 0.01, clientRate: 0.01, limitedRate: 0.01, calls: []string{"POST /v1/messages/send"}},
		{host: "erp.internal:8443", perHour: 160, durationMs: 180, failRate: 0.006, calls: []string{"GET /api/stock/*", "PATCH /api/stock/*"}},
		{host: "maps.googleapis.com", perHour: 60, durationMs: 95, clientRate: 0.02, limitedRate: 0.02, calls: []string{"GET /maps/api/geocode/json"}},
	},
	{ // Billing Worker
		{host: "api.xero.com", perHour: 70, durationMs: 780, failRate: 0.02, clientRate: 0.02, limitedRate: 0.04, calls: []string{"POST /api.xro/*/Invoices", "GET /api.xro/*/Contacts/*"}},
		{host: "openexchangerates.org", perHour: 2, durationMs: 210, calls: []string{"GET /api/latest.json"}},
	},
	{ // Marketing Site
		{host: "api.mailgun.net", perHour: 6, durationMs: 340, failRate: 0.01, clientRate: 0.05, calls: []string{"POST /v3/*/messages"}},
	},
}

// failingNow is the host with an outage in progress, so the recent ranges
// have something to show.
const (
	failingNow    = "smsc.hubtel.com"
	failingNowFor = 40 * time.Minute
)

// outgoing totals one hour of calls per host and 5 minutes, as the SDK does,
// and keeps the failed ones and the slow ones as samples.
func (s outgoingSpec) outgoing(rng *rand.Rand, hour, now time.Time, load, failRate float64) (items []ingest.OutgoingItem, samples []ingest.OutgoingSample) {
	for period := hour; period.Before(hour.Add(time.Hour)) && !period.After(now); period = period.Add(store.OutgoingPeriod) {
		it := ingest.OutgoingItem{Host: s.host, Timestamp: period.Format(time.RFC3339Nano), Buckets: make([]int64, len(store.JobBucketBounds)+1)}
		rate := failRate
		calls := poisson(rng, s.perHour*load/12)
		if s.host == failingNow && now.Sub(period) < failingNowFor {
			rate, calls = 0.6, 20+rng.IntN(15)
		}
		for range calls {
			c := s.call(rng, period, now, rate)
			switch c.Outcome {
			case store.OutgoingOK:
				it.OK++
			case store.OutgoingClientError:
				it.ClientError++
			case store.OutgoingRateLimited:
				it.RateLimited++
			case store.OutgoingServerError:
				it.ServerError++
			case store.OutgoingTimedOut:
				it.TimedOut++
			case store.OutgoingConnectionFailed:
				it.ConnectionFailed++
			}
			ms := *c.DurationMs
			it.TotalMs += ms
			it.MaxMs = max(it.MaxMs, ms)
			bucket := 0
			for bucket < len(store.JobBucketBounds) && ms > store.JobBucketBounds[bucket] {
				bucket++
			}
			it.Buckets[bucket]++
			failed := c.Outcome == store.OutgoingServerError || c.Outcome == store.OutgoingTimedOut || c.Outcome == store.OutgoingConnectionFailed
			if (failed || ms >= slowMs) && len(samples) < 20 {
				samples = append(samples, c)
			}
		}
		if calls > 0 {
			items = append(items, it)
		}
	}
	return items, samples
}

func (s outgoingSpec) call(rng *rand.Rand, period, now time.Time, failRate float64) ingest.OutgoingSample {
	at := period.Add(time.Duration(rng.Int64N(int64(store.OutgoingPeriod))))
	if at.After(now) {
		at = now
	}
	ms := int64(s.durationMs * math.Exp(rng.NormFloat64()*0.45))
	status := 200
	c := ingest.OutgoingSample{Timestamp: at.Format(time.RFC3339Nano), Host: s.host, Outcome: store.OutgoingOK, Status: &status, DurationMs: &ms, CorrelationID: newUUID()}
	what := s.calls[rng.IntN(len(s.calls))]
	for i := range what {
		if what[i] == ' ' {
			c.Method, c.Path = what[:i], what[i+1:]
			break
		}
	}
	switch roll := rng.Float64(); {
	case roll < failRate*0.5:
		c.Outcome, status = store.OutgoingServerError, 503
	case roll < failRate*0.85:
		c.Outcome, c.Status, ms = store.OutgoingTimedOut, nil, 10_000
	case roll < failRate:
		c.Outcome, c.Status, ms = store.OutgoingConnectionFailed, nil, 12
	case roll < failRate+s.clientRate:
		c.Outcome, status = store.OutgoingClientError, 422
	case roll < failRate+s.clientRate+s.limitedRate:
		c.Outcome, status = store.OutgoingRateLimited, 429
	}
	return c
}
