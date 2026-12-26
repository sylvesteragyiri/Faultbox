package ingest

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Limits for outgoing calls in telemetry batches.
const (
	maxHostLen       = 255
	maxOutgoingPath  = 200
	maxOutgoingCount = 1_000_000_000
)

// OutgoingItem totals the calls an app made to one host in one 5-minute
// period.
type OutgoingItem struct {
	Timestamp        string  `json:"timestamp"` // any time in the period; the SDK sends its start
	Host             string  `json:"host"`      // with the port when it isn't the scheme's usual one
	OK               int64   `json:"ok"`
	ClientError      int64   `json:"client_error"` // 4xx except 429
	RateLimited      int64   `json:"rate_limited"`
	ServerError      int64   `json:"server_error"`
	TimedOut         int64   `json:"timed_out"`
	ConnectionFailed int64   `json:"connection_failed"`
	TotalMs          int64   `json:"total_ms"`
	MaxMs            int64   `json:"max_ms"`
	Buckets          []int64 `json:"buckets"` // calls per duration bucket (store.JobBucketBounds, then slower)
}

// OutgoingSample is one slow or failed call. Never its query string,
// headers, body or error message.
type OutgoingSample struct {
	Timestamp     string `json:"timestamp"`
	Method        string `json:"method"`
	Host          string `json:"host"`
	Path          string `json:"path"`   // a pattern such as /v1/customers/*
	Status        *int   `json:"status"` // absent when the host didn't answer
	Outcome       string `json:"outcome"`
	DurationMs    *int64 `json:"duration_ms"`
	Origin        string `json:"origin"` // app/Services/XeroService.php:88
	CorrelationID string `json:"correlation_id"`
}

var (
	// A hostname, IP address or bracketed IPv6 address with an optional
	// port, or a group pattern such as *.myshopify.com. User info ("user:pass@") can't match.
	hostRe = regexp.MustCompile(`^(\[[0-9a-f:.]+\]|[a-z0-9._*-]+)(:[0-9]{1,5})?$`)
	// No "?", "#", "@", "%" or spaces: a path pattern never needs them, and
	// they are how a query string or an encoded email would get in.
	pathRe    = regexp.MustCompile(`^/[A-Za-z0-9._~:*/-]*$`)
	versionRe = regexp.MustCompile(`^[vV][0-9]{1,3}(\.[0-9]{1,3})?$`)
)

func (v *telemetryValidator) outgoing(i int, it OutgoingItem, env string) store.NewOutgoingCount {
	at := func(f string) string { return fmt.Sprintf("outgoing[%d].%s", i, f) }
	c := store.NewOutgoingCount{
		Environment: env, OK: it.OK, ClientError: it.ClientError, RateLimited: it.RateLimited, ServerError: it.ServerError,
		TimedOut: it.TimedOut, ConnectionFailed: it.ConnectionFailed, TotalMs: it.TotalMs, MaxMs: it.MaxMs,
	}
	c.At = v.timestamp(at("timestamp"), it.Timestamp)
	c.Host = v.host(at("host"), it.Host)
	valid := true
	for _, f := range []struct {
		name string
		n    int64
	}{
		{"ok", it.OK}, {"client_error", it.ClientError}, {"rate_limited", it.RateLimited},
		{"server_error", it.ServerError}, {"timed_out", it.TimedOut}, {"connection_failed", it.ConnectionFailed},
	} {
		if f.n < 0 || f.n > maxOutgoingCount {
			v.fail(at(f.name), "must be a count from 0 to %d", maxOutgoingCount)
			valid = false
		}
	}
	v.durations(at, it.TotalMs, it.MaxMs, c.Calls(), valid, "call")
	if !valid {
		return c
	}
	if c.Calls() == 0 {
		v.fail(at("ok"), "at least one call must be counted")
	}
	v.buckets(at("buckets"), it.Buckets, c.Buckets[:], c.Calls(), "calls")
	return c
}

// durations checks the total and longest duration of n counted things.
// counted is false when n itself was invalid.
func (v *telemetryValidator) durations(at func(string) string, totalMs, maxMs, n int64, counted bool, noun string) {
	longest := maxCommandDuration.Milliseconds()
	switch {
	case maxMs < 0 || maxMs > longest:
		v.fail(at("max_ms"), "must be from 0 to %d", longest)
	case totalMs < maxMs || (counted && totalMs/max(n, 1) > maxMs):
		v.fail(at("total_ms"), "must be at least max_ms and at most max_ms for every %s", noun)
	}
}

// buckets copies duration buckets to dst, checking that they add up to n.
func (v *telemetryValidator) buckets(field string, src, dst []int64, n int64, noun string) {
	if len(src) != len(dst) {
		v.fail(field, "must hold %d counts", len(dst))
		return
	}
	left := n
	for i, c := range src {
		if c < 0 || c > left { // also keeps the sum from overflowing
			left = -1
			break
		}
		left -= c
		dst[i] = c
	}
	if left != 0 {
		v.fail(field, "must add up to the number of %s (%d)", noun, n)
	}
}

func (v *telemetryValidator) outgoingSample(i int, it OutgoingSample, env, release string) store.NewOutgoingSample {
	at := func(f string) string { return fmt.Sprintf("outgoing_samples[%d].%s", i, f) }
	s := store.NewOutgoingSample{Environment: env, Release: release, Outcome: it.Outcome, Status: it.Status}
	s.At = v.timestamp(at("timestamp"), it.Timestamp)
	s.Host = v.host(at("host"), it.Host)
	s.Method, s.Path = v.call(at, it.Method, it.Path)
	s.Origin = v.origin(at("origin"), it.Origin)
	switch {
	case !slices.Contains(store.OutgoingOutcomes, it.Outcome):
		v.fail(at("outcome"), "must be one of %s", strings.Join(store.OutgoingOutcomes, ", "))
	case it.Outcome == store.OutgoingTimedOut || it.Outcome == store.OutgoingConnectionFailed:
		if it.Status != nil {
			v.fail(at("status"), "must be left out when the host didn't answer")
		}
	case it.Status == nil || *it.Status < 100 || *it.Status > 599:
		v.fail(at("status"), "must be an HTTP status from 100 to 599")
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
	return s
}

// call checks a call's method and path pattern, and masks the path.
func (v *telemetryValidator) call(at func(string) string, method, path string) (string, string) {
	if !methodRe.MatchString(method) {
		v.fail(at("method"), "must be an HTTP method in capitals")
	}
	if len(path) > maxOutgoingPath || !pathRe.MatchString(path) {
		v.fail(at("path"), "must be a path pattern such as /v1/customers/* (max %d characters), without a query string", maxOutgoingPath)
	}
	return method, maskPath(path)
}

func (v *telemetryValidator) host(field, host string) string {
	if host != store.OutgoingOtherHost && (len(host) > maxHostLen || !hostRe.MatchString(host)) {
		v.fail(field, "must be a lowercase host name such as api.example.com or api.example.com:8443")
	}
	return host
}

// maskPath replaces path segments that contain a digit, except versions
// such as v1, with *. The SDK already does this and more; here it makes sure
// that no client can store IDs or tokens by sending raw paths.
func maskPath(path string) string {
	segments := strings.Split(path, "/")
	for i, s := range segments {
		if strings.ContainsAny(s, "0123456789") && !versionRe.MatchString(s) {
			segments[i] = "*"
		}
	}
	return strings.Join(segments, "/")
}
