package ingest

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Limits for requests in telemetry batches.
const (
	maxRouteLen     = 255
	maxRequestCount = 1_000_000_000
)

// RequestCounts are the counters shared by a route's and the app's totals.
type RequestCounts struct {
	OK          int64   `json:"ok"`           // 1xx to 3xx
	ClientError int64   `json:"client_error"` // 4xx
	ServerError int64   `json:"server_error"` // 5xx
	TotalMs     int64   `json:"total_ms"`
	MaxMs       int64   `json:"max_ms"`
	Buckets     []int64 `json:"buckets"` // requests per duration bucket (store.JobBucketBounds, then slower)
}

// RequestItem totals the requests an app answered on one route in one hour.
type RequestItem struct {
	Timestamp string `json:"timestamp"` // any time in the hour; the SDK sends its start
	Method    string `json:"method"`    // empty for (not found) and (other)
	Route     string `json:"route"`     // a pattern such as /bookings/{id}, after the route's domain if it has one
	RequestCounts
}

// RequestMinute totals every request an app answered in one minute.
type RequestMinute struct {
	Timestamp string `json:"timestamp"` // any time in the minute; the SDK sends its start
	RequestCounts
}

// RequestSample is one slow, failed or randomly picked request. Never its
// URL, parameters, headers, body or user.
type RequestSample struct {
	Timestamp     string `json:"timestamp"` // when it was answered
	Method        string `json:"method"`
	Route         string `json:"route"`
	Status        int    `json:"status"`
	Kind          string `json:"kind"` // failed, slow or sampled
	DurationMs    *int64 `json:"duration_ms"`
	CorrelationID string `json:"correlation_id"`
	// Breakdown is what it spent its time on; older SDKs don't send it.
	Breakdown *store.TimeBreakdown `json:"breakdown"`
}

// An optional domain (with parameters and a port) and a path pattern. A "?"
// is only allowed as in {id?}, so a query string can't match, nor can a
// scheme or user info: a domain has no "/" or "@".
var routeRe = regexp.MustCompile(`^([A-Za-z0-9._-]|\{[A-Za-z0-9_]+\})*(:[0-9]{1,5})?/([^\s\pC?#{}\\]|\{[\pL0-9_:]+\??\})*$`)

func (v *telemetryValidator) requestCounts(at func(string) string, it RequestCounts) store.RequestCounts {
	c := store.RequestCounts{OK: it.OK, ClientError: it.ClientError, ServerError: it.ServerError, TotalMs: it.TotalMs, MaxMs: it.MaxMs}
	valid := true
	for _, f := range []struct {
		name string
		n    int64
	}{{"ok", it.OK}, {"client_error", it.ClientError}, {"server_error", it.ServerError}} {
		if f.n < 0 || f.n > maxRequestCount {
			v.fail(at(f.name), "must be a count from 0 to %d", maxRequestCount)
			valid = false
		}
	}
	v.durations(at, it.TotalMs, it.MaxMs, c.Requests(), valid, "request")
	if !valid {
		return c
	}
	if c.Requests() == 0 {
		v.fail(at("ok"), "at least one request must be counted")
	}
	v.buckets(at("buckets"), it.Buckets, c.D[:], c.Requests(), "requests")
	return c
}

func (v *telemetryValidator) request(i int, it RequestItem, env string) store.NewRequestCount {
	at := func(f string) string { return fmt.Sprintf("requests[%d].%s", i, f) }
	c := store.NewRequestCount{Environment: env}
	c.At = v.timestamp(at("timestamp"), it.Timestamp)
	c.Method, c.Route = v.route(at, it.Method, it.Route)
	c.RequestCounts = v.requestCounts(at, it.RequestCounts)
	return c
}

func (v *telemetryValidator) requestMinute(i int, it RequestMinute, env string) store.NewRequestMinute {
	at := func(f string) string { return fmt.Sprintf("request_minutes[%d].%s", i, f) }
	c := store.NewRequestMinute{Environment: env}
	c.At = v.timestamp(at("timestamp"), it.Timestamp)
	c.RequestCounts = v.requestCounts(at, it.RequestCounts)
	return c
}

func (v *telemetryValidator) requestSample(i int, it RequestSample, env, release string) store.NewRequestSample {
	at := func(f string) string { return fmt.Sprintf("request_samples[%d].%s", i, f) }
	s := store.NewRequestSample{Environment: env, Release: release, Status: it.Status, Kind: it.Kind}
	s.At = v.timestamp(at("timestamp"), it.Timestamp)
	s.Method, s.Route = v.route(at, it.Method, it.Route)
	switch {
	case it.Status < 100 || it.Status > 599:
		v.fail(at("status"), "must be an HTTP status from 100 to 599")
	case !slices.Contains(store.RequestKinds, it.Kind):
		v.fail(at("kind"), "must be one of %s", strings.Join(store.RequestKinds, ", "))
	case (it.Kind == store.RequestFailed) != (it.Status >= 500):
		v.fail(at("kind"), "must be failed for a status from 500, and only then")
	}
	switch {
	case it.DurationMs == nil:
		v.fail(at("duration_ms"), "is required")
	case *it.DurationMs < 0 || *it.DurationMs > maxCommandDuration.Milliseconds():
		v.fail(at("duration_ms"), "must be from 0 to %d", maxCommandDuration.Milliseconds())
	default:
		s.DurationMs = *it.DurationMs
	}
	s.CorrelationID = truncate(strings.TrimSpace(it.CorrelationID), 200)
	s.Breakdown = v.breakdown(at("breakdown"), it.Breakdown)
	return s
}

// route checks a method and route pattern. The two groups in brackets have
// no method, and HEAD counts as GET. Errors never repeat the route: a bad one
// may hold what it shouldn't.
func (v *telemetryValidator) route(at func(string) string, method, route string) (string, string) {
	if route == store.RequestNotFound || route == store.RequestOther {
		return "", route
	}
	if !methodRe.MatchString(method) {
		v.fail(at("method"), "must be an HTTP method in capitals")
	}
	if method == "HEAD" {
		method = "GET"
	}
	if len(route) > maxRouteLen || !routeRe.MatchString(route) {
		v.fail(at("route"), "must be a route pattern such as /bookings/{id} (max %d bytes), without a scheme or query string", maxRouteLen)
	}
	return method, route
}
