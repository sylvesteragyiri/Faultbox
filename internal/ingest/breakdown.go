package ingest

import (
	"fmt"
	"regexp"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// maxBreakdownParts bounds the queries and calls listed in one breakdown. The
// SDK sends the slowest 5 of each.
const maxBreakdownParts = 20

// actionRe is a controller's class, with its method: App\Http\Controllers\InvoiceController@show.
var actionRe = regexp.MustCompile(`^[A-Za-z_\\][A-Za-z0-9_\\]*(@[A-Za-z_][A-Za-z0-9_]*)?$`)

// breakdown checks what a request or job run spent its time on, by the rules
// of queries and calls, and masks any value still in it. field names it.
func (v *telemetryValidator) breakdown(field string, b *store.TimeBreakdown) *store.TimeBreakdown {
	if b == nil {
		return nil
	}
	out := *b
	if b.Action != "" && (len(b.Action) > maxOriginLen || !actionRe.MatchString(b.Action)) {
		v.fail(field+".action", "must be a controller and method such as App\\Http\\Controllers\\InvoiceController@show, or Closure")
	}
	v.breakdownTotal(field, "queries", "query_us", b.Queries, b.QueryUs)
	v.breakdownTotal(field, "calls", "call_us", b.Calls, b.CallUs)
	if len(b.Parts) > maxBreakdownParts {
		v.fail(field+".parts", "must hold at most %d", maxBreakdownParts)
		return nil
	}
	out.Parts = make([]store.BreakdownPart, len(b.Parts))
	for i, p := range b.Parts {
		at := func(f string) string { return fmt.Sprintf("%s.parts[%d].%s", field, i, f) }
		clean := store.BreakdownPart{Kind: p.Kind, Times: p.Times, Us: p.Us, StartUs: p.StartUs, Origin: v.origin(at("origin"), p.Origin)}
		if p.Times < 1 || p.Times > maxQueryCount {
			v.fail(at("times"), "must be from 1 to %d", maxQueryCount)
		}
		if p.Us < 0 || p.Us > maxQueryUs {
			v.fail(at("us"), "must be from 0 to %d", maxQueryUs)
		}
		if p.StartUs != nil && (*p.StartUs < 0 || *p.StartUs > maxQueryUs) {
			v.fail(at("start_us"), "must be from 0 to %d", maxQueryUs)
		}
		switch p.Kind {
		case store.PartQuery:
			clean.Connection = v.connection(at("connection"), p.Connection)
			clean.SQL = v.sql(at("sql"), p.SQL)
		case store.PartCall:
			clean.Method, clean.Path = v.call(at, p.Method, p.Path)
			clean.Host, clean.Failed = v.host(at("host"), p.Host), p.Failed
			if p.Failed < 0 || p.Failed > p.Times {
				v.fail(at("failed"), "must be from 0 to times")
			}
		default:
			v.fail(at("kind"), "must be %s or %s", store.PartQuery, store.PartCall)
		}
		out.Parts[i] = clean
	}
	return &out
}

// breakdownTotal checks a count and its time, which come together or not at all.
func (v *telemetryValidator) breakdownTotal(field, count, us string, n, total *int64) {
	switch {
	case (n == nil) != (total == nil):
		v.fail(field+"."+us, "must come with %s, and only then", count)
	case n == nil:
	case *n < 0 || *n > maxQueryCount:
		v.fail(field+"."+count, "must be a count from 0 to %d", maxQueryCount)
	case *total < 0 || *total > maxQueryUs:
		v.fail(field+"."+us, "must be from 0 to %d", maxQueryUs)
	}
}

// origin checks the optional line of the app that ran a query or made a call.
func (v *telemetryValidator) origin(field, origin string) string {
	if origin != "" && (len(origin) > maxOriginLen || !originRe.MatchString(origin)) {
		v.fail(field, "must be a file in the app such as app/Models/User.php:42 (max %d bytes)", maxOriginLen)
	}
	return origin
}
