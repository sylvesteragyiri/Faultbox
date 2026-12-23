package ingest

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Limits for Octane reports.
const (
	maxOctaneHost    = 100
	maxOctaneRoute   = 255
	maxOctaneUser    = 64
	maxOctaneAge     = 366 * 24 * time.Hour // a worker may run for months
	maxOctaneMemory  = 1 << 40
	maxOctaneWorkers = 100_000
	octaneNoRoute    = "(no route)"
)

// OctaneReport is the state of an app's Octane workers, sent once a minute.
type OctaneReport struct {
	Workers    []OctaneWorkerItem     `json:"workers"`
	Samples    []OctaneSampleItem     `json:"samples"`
	Requests   []OctaneRequestItem    `json:"requests"`
	Saturation []OctaneSaturationItem `json:"saturation"`
}

// OctaneWorkerItem is one worker, from its start to its end.
type OctaneWorkerItem struct {
	ID        string `json:"id"` // a new one each time a worker starts
	Host      string `json:"host"`
	State     string `json:"state"`  // idle, busy, stopped or crashed
	Reason    string `json:"reason"` // why it crashed
	StartedAt string `json:"started_at"`
	ActiveAt  string `json:"active_at"`
	Requests  int64  `json:"requests"`
	Streams   int64  `json:"streams"`
	Memory    int64  `json:"memory"` // bytes
}

// OctaneSampleItem is a worker's memory at one moment.
type OctaneSampleItem struct {
	WorkerID  string `json:"worker_id"`
	Timestamp string `json:"timestamp"`
	Memory    int64  `json:"memory"`
	Requests  int64  `json:"requests"`
}

// OctaneRequestItem is a request that ran past its threshold, or that a
// worker crashed in. Never its URL, query string or parameter values.
type OctaneRequestItem struct {
	ID         string `json:"id"`
	WorkerID   string `json:"worker_id"`
	Host       string `json:"host"`
	Method     string `json:"method"`
	Route      string `json:"route"` // a pattern such as /orders/{order}
	UserID     string `json:"user_id"`
	Stream     bool   `json:"stream"`
	Stuck      bool   `json:"stuck"`
	End        string `json:"end"` // running until it ends
	StartedAt  string `json:"started_at"`
	DurationMs int64  `json:"duration_ms"`
}

// OctaneSaturationItem counts one host's workers.
type OctaneSaturationItem struct {
	Host      string `json:"host"`
	Timestamp string `json:"timestamp"`
	Busy      int64  `json:"busy"`
	Total     int64  `json:"total"`
}

var (
	octaneHostRe = regexp.MustCompile(`^[a-z0-9._-]+$`)
	// Path segments of plain characters and {parameters}. A query string, an
	// email address or an encoded value can't match.
	octaneRouteRe = regexp.MustCompile(`^/([A-Za-z0-9._~:*/-]|\{[A-Za-z0-9_:]+\??\})*$`)
	// A segment that is a value rather than a word: a number, UUID or hash.
	octaneValueRe = regexp.MustCompile(`^([0-9]+|[0-9a-fA-F-]{16,})$`)
)

func (v *telemetryValidator) octane(r *OctaneReport, env string) *store.NewOctaneReport {
	if r == nil {
		return nil
	}
	out := &store.NewOctaneReport{Environment: env}
	for i, it := range r.Workers {
		if v.full() {
			break
		}
		at := func(f string) string { return fmt.Sprintf("octane.workers[%d].%s", i, f) }
		w := store.NewOctaneWorker{State: it.State, Requests: it.Requests, Streams: it.Streams, Memory: it.Memory}
		w.UUID = v.id(at("id"), it.ID)
		w.Host = v.octaneHost(at("host"), it.Host)
		v.oneOf(at("state"), it.State, store.OctaneStates)
		if it.State == store.OctaneCrashed {
			v.oneOf(at("reason"), it.Reason, store.OctaneReasons)
			w.Reason = it.Reason
		}
		w.StartedAt = v.longAgo(at("started_at"), it.StartedAt)
		w.ActiveAt = v.longAgo(at("active_at"), it.ActiveAt)
		v.between(at("requests"), it.Requests, maxCacheCount)
		v.between(at("streams"), it.Streams, maxCacheCount)
		v.between(at("memory"), it.Memory, maxOctaneMemory)
		out.Workers = append(out.Workers, w)
	}
	for i, it := range r.Samples {
		if v.full() {
			break
		}
		at := func(f string) string { return fmt.Sprintf("octane.samples[%d].%s", i, f) }
		s := store.NewOctaneSample{Memory: it.Memory, Requests: it.Requests}
		s.WorkerUUID = v.id(at("worker_id"), it.WorkerID)
		s.At = v.timestamp(at("timestamp"), it.Timestamp)
		v.between(at("memory"), it.Memory, maxOctaneMemory)
		v.between(at("requests"), it.Requests, maxCacheCount)
		out.Samples = append(out.Samples, s)
	}
	for i, it := range r.Requests {
		if v.full() {
			break
		}
		at := func(f string) string { return fmt.Sprintf("octane.requests[%d].%s", i, f) }
		q := store.NewOctaneRequest{Method: it.Method, Stream: it.Stream, Stuck: it.Stuck, End: it.End, DurationMs: it.DurationMs}
		q.UUID = v.id(at("id"), it.ID)
		q.WorkerUUID = v.id(at("worker_id"), it.WorkerID)
		q.Host = v.octaneHost(at("host"), it.Host)
		if !methodRe.MatchString(it.Method) {
			v.fail(at("method"), "must be an HTTP method in capitals")
		}
		if it.Route != octaneNoRoute && (len(it.Route) > maxOctaneRoute || !octaneRouteRe.MatchString(it.Route)) {
			v.fail(at("route"), "must be a route pattern such as /orders/{order} (max %d characters), without a query string", maxOctaneRoute)
		}
		q.Route = maskRoute(it.Route)
		q.UserID = truncate(strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, it.UserID)), maxOctaneUser)
		v.oneOf(at("end"), it.End, store.OctaneEnds)
		q.StartedAt = v.longAgo(at("started_at"), it.StartedAt)
		v.between(at("duration_ms"), it.DurationMs, maxOctaneAge.Milliseconds())
		out.Requests = append(out.Requests, q)
	}
	for i, it := range r.Saturation {
		if v.full() {
			break
		}
		at := func(f string) string { return fmt.Sprintf("octane.saturation[%d].%s", i, f) }
		s := store.NewOctaneSaturation{Busy: it.Busy, Total: it.Total}
		s.Host = v.octaneHost(at("host"), it.Host)
		s.At = v.timestamp(at("timestamp"), it.Timestamp)
		if it.Total < 1 || it.Total > maxOctaneWorkers {
			v.fail(at("total"), "must be from 1 to %d", maxOctaneWorkers)
		} else {
			v.between(at("busy"), it.Busy, it.Total)
		}
		out.Saturation = append(out.Saturation, s)
	}
	return out
}

func (v *telemetryValidator) octaneHost(field, host string) string {
	if len(host) > maxOctaneHost || !octaneHostRe.MatchString(host) {
		v.fail(field, "must be a lowercase host name (max %d characters)", maxOctaneHost)
	}
	return host
}

func (v *telemetryValidator) oneOf(field, s string, allowed []string) {
	if !slices.Contains(allowed, s) {
		v.fail(field, "must be one of %s", strings.Join(allowed, ", "))
	}
}

func (v *telemetryValidator) between(field string, n, limit int64) {
	if n < 0 || n > limit {
		v.fail(field, "must be from 0 to %d", limit)
	}
}

// longAgo is timestamp for the start of something that may still be running.
func (v *telemetryValidator) longAgo(field, s string) time.Time {
	ts, err := time.Parse(time.RFC3339Nano, s)
	switch {
	case err != nil:
		v.fail(field, "must be an RFC 3339 date-time")
	case ts.Before(v.now.Add(-maxOctaneAge)):
		v.fail(field, "is more than a year in the past")
	case ts.After(v.now.Add(MaxFutureSkew)):
		v.fail(field, "is more than 5 minutes in the future; check the server clock")
	}
	return ts.UTC()
}

// maskRoute replaces segments that are values with *, for clients that send
// paths instead of patterns.
func maskRoute(route string) string {
	segments := strings.Split(route, "/")
	for i, s := range segments {
		if octaneValueRe.MatchString(s) {
			segments[i] = "*"
		}
	}
	return strings.Join(segments, "/")
}
