package ingest

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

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
	s := store.NewQuerySample{Environment: env, Release: release, Kind: it.Kind, Times: it.Times, Origin: it.Origin}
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
	if it.Origin != "" && (len(it.Origin) > maxOriginLen || !originRe.MatchString(it.Origin)) {
		v.fail(at("origin"), "must be a file in the app such as app/Models/User.php:42 (max %d bytes)", maxOriginLen)
	}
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
	if s = maskSQL(s); s == "" {
		v.fail(field, "is required")
	}
	return s
}

// quotedNameRe is what a double-quoted part of a statement may hold to be a
// name rather than a value: MySQL quotes values that way too.
var quotedNameRe = regexp.MustCompile(`^[A-Za-z0-9_$.]{1,64}$`)

// maskSQL replaces the values in a statement with "?" and drops comments, so
// a misconfigured client can't store them. The SDK already did both
// (QueryMonitor), knowing the database; this pass doesn't, so when in doubt it
// masks. A statement without values comes out as it went in, with runs of
// whitespace as one space.
func maskSQL(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	space := false // whether whitespace or a comment came before
	last := byte(0)
	put := func(part string) {
		if part == "" {
			return
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteString(part)
		last = part[len(part)-1]
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c <= ' ' || c == 0x7f:
			space = true
			i++
		case strings.HasPrefix(s[i:], "/*"):
			space = true
			i = endAfter(s, i+2, "*/")
		case strings.HasPrefix(s[i:], "--"):
			space = true
			i = endAfter(s, i+2, "\n")
		case c == '\'':
			i = endOfQuoted(s, i)
			put("?")
		case c == '"':
			end := endOfQuoted(s, i)
			if part := s[i:end]; len(part) > 2 && quotedNameRe.MatchString(part[1:len(part)-1]) {
				put(part)
			} else {
				put("?")
			}
			i = end
		case c == '`':
			end := endOfQuoted(s, i)
			put(s[i:end])
			i = end
		case isDigit(c) && (space || !isWordByte(last)):
			for i < len(s) && (isWordByte(s[i]) || s[i] == '.') {
				i++
			}
			put("?")
		case isWordByte(c):
			start := i
			for i < len(s) && isWordByte(s[i]) {
				i++
			}
			put(s[start:i])
		default:
			put(s[i : i+1])
			i++
		}
	}
	return b.String()
}

// endAfter is the position after the next marker, or the end.
func endAfter(s string, from int, marker string) int {
	if i := strings.Index(s[from:], marker); i >= 0 {
		return from + i + len(marker)
	}
	return len(s)
}

// endOfQuoted is the position after the quoted part starting at i. A doubled
// quote is part of it, and one that never ends runs to the end. So does one
// with a backslash before a quote: that ends a value in PostgreSQL but not in
// MySQL, and guessing wrong would take the rest of the value for SQL.
func endOfQuoted(s string, i int) int {
	quote := s[i]
	for i++; i < len(s); i++ {
		if s[i] != quote {
			continue
		}
		if i+1 < len(s) && s[i+1] == quote {
			i++
			continue
		}
		if s[i-1] == '\\' && quote != '`' {
			return len(s)
		}
		return i + 1
	}
	return len(s)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// isWordByte reports whether c can be part of a name; bytes above ASCII are
// letters of another script.
func isWordByte(c byte) bool {
	return c == '_' || c == '$' || isDigit(c) || (c|0x20 >= 'a' && c|0x20 <= 'z') || c >= 0x80
}
