package main

import (
	"math"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// requestSpec is one route an app answers: how often, how fast, and how
// often it ends in a 4xx or 5xx.
type requestSpec struct {
	route      string // "GET /products/{slug}", or a group without a method
	perHour    float64
	durationMs float64 // typical
	failRate   float64 // 5xx
	clientRate float64 // 4xx
}

// requestsFor follows the order of projects.
var requestsFor = [][]requestSpec{
	{ // Shop API
		{route: "GET /", perHour: 620, durationMs: 85},
		{route: "GET /products", perHour: 540, durationMs: 140},
		{route: "GET /products/{slug}", perHour: 980, durationMs: 110, failRate: 0.002, clientRate: 0.02},
		{route: "GET /search", perHour: 260, durationMs: 480, failRate: 0.001, clientRate: 0.01},
		{route: "GET /cart", perHour: 310, durationMs: 60},
		{route: "POST /cart/items", perHour: 150, durationMs: 95, clientRate: 0.04},
		{route: "DELETE /cart/items/{item}", perHour: 35, durationMs: 70, clientRate: 0.02},
		{route: "POST /cart/coupon", perHour: 28, durationMs: 75, failRate: 0.03, clientRate: 0.35},
		{route: "POST /checkout", perHour: 42, durationMs: 1350, failRate: 0.02, clientRate: 0.08},
		{route: "GET /orders/{order}", perHour: 120, durationMs: 130, clientRate: 0.03},
		{route: "POST /login", perHour: 60, durationMs: 290, clientRate: 0.22},
		{route: "GET /api/v1/stock/{sku}", perHour: 700, durationMs: 22, failRate: 0.001, clientRate: 0.01},
		{route: "POST /webhooks/paystack", perHour: 40, durationMs: 55, clientRate: 0.01},
		{route: "GET /admin/reports/sales", perHour: 3, durationMs: 5200, failRate: 0.05},
		{route: store.RequestNotFound, perHour: 70, durationMs: 9, clientRate: 1},
	},
	{ // Billing Worker: mostly queues, with a small API
		{route: "GET /api/invoices", perHour: 60, durationMs: 160, clientRate: 0.02},
		{route: "GET /api/invoices/{invoice}/pdf", perHour: 18, durationMs: 1900, failRate: 0.02, clientRate: 0.02},
		{route: "POST /api/subscriptions", perHour: 6, durationMs: 820, failRate: 0.01, clientRate: 0.1},
		{route: "POST /webhooks/stripe", perHour: 75, durationMs: 48, failRate: 0.004},
		{route: store.RequestNotFound, perHour: 4, durationMs: 6, clientRate: 1},
	},
	{ // Marketing Site
		{route: "GET /", perHour: 210, durationMs: 45},
		{route: "GET /pricing", perHour: 80, durationMs: 40},
		{route: "GET /blog", perHour: 60, durationMs: 70},
		{route: "GET /blog/{post}", perHour: 130, durationMs: 65, failRate: 0.006, clientRate: 0.03},
		{route: "POST /newsletter", perHour: 4, durationMs: 900, failRate: 0.03, clientRate: 0.12},
		{route: "GET {country}.example.com/", perHour: 25, durationMs: 50},
		{route: store.RequestNotFound, perHour: 95, durationMs: 5, clientRate: 1},
	},
}

// adminRequests are the Shop API's back office: many routes with few requests
// each, so that the routes table has more than one page.
func adminRequests() []requestSpec {
	var out []requestSpec
	for i, name := range []string{"addresses", "audits", "banners", "brands", "categories", "coupons", "customers", "exports", "payouts", "products",
		"refunds", "reviews", "roles", "shipments", "suppliers", "taxes", "warehouses"} {
		all, one := "/admin/"+name, "/admin/"+name+"/{id}"
		busy := 0.2 + float64(i%5)*0.15
		out = append(out,
			requestSpec{route: "GET " + all, perHour: busy * 2, durationMs: 180},
			requestSpec{route: "GET " + one, perHour: busy, durationMs: 90, clientRate: 0.02},
			requestSpec{route: "GET " + all + "/export", perHour: busy / 4, durationMs: 900, failRate: 0.02},
			requestSpec{route: "POST " + all, perHour: busy / 2, durationMs: 210, clientRate: 0.1},
			requestSpec{route: "PUT " + one, perHour: busy / 2, durationMs: 160, clientRate: 0.06},
			requestSpec{route: "DELETE " + one, perHour: busy / 5, durationMs: 70, clientRate: 0.03},
		)
	}
	return out
}

// incidentRoute fails during the Shop API's incident (telemetryFor).
const incidentRoute = "POST /checkout"

// requestSampleRate is higher than the SDK's default, so quiet demo routes
// have examples too.
const requestSampleRate = 0.02

// addRequests totals one hour of requests per route and minute, as the SDK
// does, and keeps some of them as examples.
func addRequests(b *ingest.TelemetryBatch, specs []requestSpec, rng *rand.Rand, hour, now time.Time, load float64, failRate func(string, float64) float64) {
	empty := func() ingest.RequestCounts {
		return ingest.RequestCounts{Buckets: make([]int64, len(store.JobBucketBounds)+1)}
	}
	minutes := make([]ingest.RequestMinute, 60)
	for i := range minutes {
		at := hour.Add(time.Duration(i) * time.Minute)
		minutes[i] = ingest.RequestMinute{Timestamp: at.Format(time.RFC3339Nano), RequestCounts: empty()}
	}
	span := min(time.Hour, now.Sub(hour)) // an hour still going has fewer requests
	if span <= 0 {
		return
	}
	for _, s := range specs {
		method, route, ok := strings.Cut(s.route, " ")
		if !ok || strings.HasPrefix(s.route, "(") {
			method, route = "", s.route
		}
		it := ingest.RequestItem{Timestamp: hour.Format(time.RFC3339Nano), Method: method, Route: route, RequestCounts: empty()}
		fail := failRate(s.route, s.failRate)
		n := poisson(rng, s.perHour*load*span.Hours())
		kept := map[string]int{}
		for range n {
			at := hour.Add(time.Duration(rng.Int64N(int64(span))))
			ms := int64(s.durationMs * math.Exp(rng.NormFloat64()*0.5))
			status, kind := 200, ""
			switch roll := rng.Float64(); {
			case roll < fail:
				status, kind = 500, store.RequestFailed
			case roll < fail+s.clientRate:
				status = 422
				if method == "" || method == "GET" {
					status = 404
				}
			}
			switch {
			case kind != "":
			case ms >= slowMs:
				kind = store.RequestSlow
			case rng.Float64() < requestSampleRate:
				kind = store.RequestSampled
			}
			countRequest(&it.RequestCounts, status, ms)
			countRequest(&minutes[int(at.Sub(hour)/time.Minute)].RequestCounts, status, ms)
			if kind != "" && kept[kind] < 2 {
				kept[kind]++
				b.RequestSamples = append(b.RequestSamples, ingest.RequestSample{
					Timestamp: at.Format(time.RFC3339Nano), Method: method, Route: route, Status: status, Kind: kind, DurationMs: &ms, CorrelationID: newUUID(),
				})
			}
		}
		if n > 0 {
			b.Requests = append(b.Requests, it)
		}
	}
	// Totals per minute are only kept for a while, so older ones would go
	// with the server's first sweep.
	if now.Sub(hour) > store.DefaultShortRetentionHours*time.Hour {
		return
	}
	for _, m := range minutes {
		if m.OK+m.ClientError+m.ServerError > 0 {
			b.RequestMinutes = append(b.RequestMinutes, m)
		}
	}
}

func countRequest(c *ingest.RequestCounts, status int, ms int64) {
	switch {
	case status >= 500:
		c.ServerError++
	case status >= 400:
		c.ClientError++
	default:
		c.OK++
	}
	c.TotalMs += ms
	c.MaxMs = max(c.MaxMs, ms)
	bucket := 0
	for bucket < len(store.JobBucketBounds) && ms > store.JobBucketBounds[bucket] {
		bucket++
	}
	c.Buckets[bucket]++
}
