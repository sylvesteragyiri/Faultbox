package ingest

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sylvesteragyiri/faultbox/internal/sqlmask"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Limits for database queries in telemetry batches.
const (
	maxSQLLen     = 4000
	maxOriginLen  = 255
	maxQueryCount = 1_000_000_000
	maxQueryUs    = int64(7*24*3600) * 1_000_000 // 7 days, as for other durations
)

// QueryCounts are the counters shared by a shape's and a connection's totals.
type QueryCounts struct {
	Count   int64   `json:"count"`
	TotalUs int64   `json:"total_us"`
	MaxUs   int64   `json:"max_us"`
	Buckets []int64 `json:"buckets"` // queries per duration bucket (store.QueryBucketBounds, then slower)
}

// QueryItem totals the queries of one shape on one connection in one hour.
type QueryItem struct {
	Timestamp  string `json:"timestamp"` // any time in the hour; the SDK sends its start
	Connection string `json:"connection"`
	SQL        string `json:"sql"` // without values: select * from users where id = ?
	QueryCounts
	Repeated   int64 `json:"repeated"`    // requests, jobs and commands that ran it many times
	MaxRepeats int64 `json:"max_repeats"` // the most times one of those ran it
}

// QueryMinute totals every query on one connection in one minute.
type QueryMinute struct {
	Timestamp  string `json:"timestamp"` // any time in the minute; the SDK sends its start
	Connection string `json:"connection"`
	QueryCounts
}

// QuerySourceItem totals what one route, job or command needed in one hour.
type QuerySourceItem struct {
	Timestamp  string `json:"timestamp"`
	Kind       string `json:"kind"` // request, job or command; empty for (other)
	Name       string `json:"name"` // GET /bookings/{id}, a job class or a command
	Runs       int64  `json:"runs"` // those that ran at least one query
	Queries    int64  `json:"queries"`
	TotalUs    int64  `json:"total_us"`
	MaxQueries int64  `json:"max_queries"` // the most in one run
}

// QuerySample is one slow query, or one repeated many times in the same
// request, job or command. Never its bindings.
type QuerySample struct {
	Timestamp     string `json:"timestamp"`
	Kind          string `json:"kind"` // slow or repeated
	Connection    string `json:"connection"`
	SQL           string `json:"sql"`
	DurationUs    *int64 `json:"duration_us"` // of all its repeats together
	Times         int64  `json:"times"`       // 1 for a slow query
	Origin        string `json:"origin"`      // app/Models/User.php:42
	SourceKind    string `json:"source_kind"` // as in QuerySourceItem; empty when unknown
	Source        string `json:"source"`
	CorrelationID string `json:"correlation_id"`
}

// originRe is a file below the app's directory, with an optional line.
var originRe = regexp.MustCompile(`^[^\s\pC:/\\?#][^\pC:\\?#]*(:[0-9]{1,7})?$`)

func (v *telemetryValidator) queryCounts(at func(string) string, it QueryCounts) store.QueryCounts {
	c := store.QueryCounts{Queries: it.Count, TotalUs: it.TotalUs, MaxUs: it.MaxUs}
	if it.Count < 1 || it.Count > maxQueryCount {
		v.fail(at("count"), "must be from 1 to %d", maxQueryCount)
		return c
	}
	switch {
	case it.MaxUs < 0 || it.MaxUs > maxQueryUs:
		v.fail(at("max_us"), "must be from 0 to %d", maxQueryUs)
	case it.TotalUs < it.MaxUs || it.TotalUs/it.Count > it.MaxUs:
		v.fail(at("total_us"), "must be at least max_us and at most max_us for every query")
	}
	v.buckets(at("buckets"), it.Buckets, c.D[:], it.Count, "queries")
	return c
}

func (v *telemetryValidator) query(i int, it QueryItem, env string) store.NewQueryCount {
	at := func(f string) string { return fmt.Sprintf("queries[%d].%s", i, f) }
	c := store.NewQueryCount{Environment: env, Repeated: it.Repeated, MaxRepeats: it.MaxRepeats}
	c.At = v.timestamp(at("timestamp"), it.Timestamp)
	c.Connection = v.connection(at("connection"), it.Connection)
	c.SQL = v.sql(at("sql"), it.SQL)
	c.QueryCounts = v.queryCounts(at, it.QueryCounts)
	if it.Repeated < 0 || it.Repeated > maxQueryCount {
		v.fail(at("repeated"), "must be a count from 0 to %d", maxQueryCount)
	}
	if it.MaxRepeats < 0 || it.MaxRepeats > maxQueryCount || (it.MaxRepeats > 0) != (it.Repeated > 0) {
		v.fail(at("max_repeats"), "must be a count from 1 to %d with repeated, and 0 without", maxQueryCount)
	}
	return c
}

func (v *telemetryValidator) queryMinute(i int, it QueryMinute, env string) store.NewQueryMinute {
	at := func(f string) string { return fmt.Sprintf("query_minutes[%d].%s", i, f) }
	c := store.NewQueryMinute{Environment: env}
	c.At = v.timestamp(at("timestamp"), it.Timestamp)
	c.Connection = v.connection(at("connection"), it.Connection)
	c.QueryCounts = v.queryCounts(at, it.QueryCounts)
	return c
}

func (v *telemetryValidator) querySource(i int, it QuerySourceItem, env string) store.NewQuerySource {
	at := func(f string) string { return fmt.Sprintf("query_sources[%d].%s", i, f) }
	c := store.NewQuerySource{Environment: env}
	c.At = v.timestamp(at("timestamp"), it.Timestamp)
	c.QuerySource = v.source(at("kind"), at("name"), it.Kind, it.Name)
	c.QuerySourceCounts = store.QuerySourceCounts{Runs: it.Runs, Queries: it.Queries, TotalUs: it.TotalUs, MaxQueries: it.MaxQueries}
	if it.Runs < 1 || it.Runs > maxQueryCount {
		v.fail(at("runs"), "must be from 1 to %d", maxQueryCount)
		return c
	}
	if it.MaxQueries < 1 || it.MaxQueries > maxQueryCount {
		v.fail(at("max_queries"), "must be from 1 to %d", maxQueryCount)
	} else if it.Queries < max(it.Runs, it.MaxQueries) || (it.Queries-1)/it.Runs >= it.MaxQueries {
		v.fail(at("queries"), "must be at least one for every run, and at most max_queries")
	}
	if it.TotalUs < 0 || it.TotalUs/it.Runs > maxQueryUs {
		v.fail(at("total_us"), "must be from 0 to %d for every run", maxQueryUs)
	}
	return c
}

func (v *telemetryValidator) querySample(i int, it QuerySample, env, release string) store.NewQuerySample {
	at := func(f string) string { return fmt.Sprintf("query_samples[%d].%s", i, f) }
	s := store.NewQuerySample{Environment: env, Release: release, Kind: it.Kind, Times: it.Times}
	s.At = v.timestamp(at("timestamp"), it.Timestamp)
	s.Connection = v.connection(at("connection"), it.Connection)
	s.SQL = v.sql(at("sql"), it.SQL)
	switch {
	case !slices.Contains(store.QueryKinds, it.Kind):
		v.fail(at("kind"), "must be one of %s", strings.Join(store.QueryKinds, ", "))
	case it.Times < 1 || it.Times > maxQueryCount || (it.Kind == store.QuerySlow && it.Times != 1):
		v.fail(at("times"), "must be 1 for a slow query, and from 1 to %d for a repeated one", maxQueryCount)
	}
	switch {
	case it.DurationUs == nil:
		v.fail(at("duration_us"), "is required")
	case *it.DurationUs < 0 || *it.DurationUs > maxQueryUs:
		v.fail(at("duration_us"), "must be from 0 to %d", maxQueryUs)
	default:
		s.DurationUs = *it.DurationUs
	}
	s.Origin = v.origin(at("origin"), it.Origin)
	if it.SourceKind != "" || it.Source != "" {
		s.Source = v.source(at("source_kind"), at("source"), it.SourceKind, it.Source)
	}
	s.CorrelationID = truncate(strings.TrimSpace(it.CorrelationID), 200)
	return s
}

func (v *telemetryValidator) connection(field, name string) string {
	if name == store.QueryOther {
		return name
	}
	return v.channel(field, name)
}

// source checks what ran a query, by the rules of requests, jobs and commands.
func (v *telemetryValidator) source(kindField, nameField, kind, name string) store.QuerySource {
	if name == store.QueryOther {
		return store.QuerySource{Name: name}
	}
	nameOnly := func(string) string { return nameField }
	switch kind {
	case store.QueryInRequest:
		method, route, ok := strings.Cut(name, " ")
		if !ok || name == store.RequestNotFound {
			method, route = "", name
		}
		if method, route = v.route(nameOnly, method, route); method != "" {
			route = method + " " + route
		}
		return store.QuerySource{Kind: kind, Name: route}
	case store.QueryInJob:
		return store.QuerySource{Kind: kind, Name: v.class(nameField, name, false)}
	case store.QueryInCommand:
		if len(name) > maxCommandLen || !commandRe.MatchString(name) {
			v.fail(nameField, "must be an artisan command name such as migrate or app:sync-orders")
		}
		return store.QuerySource{Kind: kind, Name: name}
	}
	v.fail(kindField, "must be one of %s", strings.Join(store.QuerySourceKinds, ", "))
	return store.QuerySource{}
}

// sql checks a statement and masks any value still in it.
func (v *telemetryValidator) sql(field, s string) string {
	if s == store.QueryOther {
		return s
	}
	if len(s) > maxSQLLen || !utf8.ValidString(s) {
		v.fail(field, "must be a statement without its values, at most %d bytes", maxSQLLen)
		return ""
	}
	if s = sqlmask.Mask(s); s == "" {
		v.fail(field, "is required")
	}
	return s
}
