package main

import (
	"math"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// callSpec is a call to another service that a route or job makes. Its host
// is one of outgoingFor.
type callSpec struct {
	host, call string // "POST /v1/messages/send"
	origin     string
}

// workSpec is the code behind a route or job.
type workSpec struct {
	action string // of a route
	calls  []callSpec
}

// worksFor follows the order of projects. Keys are as in requestsFor and
// telemetryFor; their queries are those in queriesFor.
var worksFor = []map[string]workSpec{
	{ // Shop API
		"GET /":                      {action: `App\Http\Controllers\HomeController@__invoke`},
		"GET /products":              {action: `App\Http\Controllers\ProductController@index`},
		"GET /products/{slug}":       {action: `App\Http\Controllers\ProductController@show`},
		"GET /search":                {action: `App\Http\Controllers\SearchController@__invoke`},
		"GET /cart":                  {action: `App\Http\Controllers\CartController@show`},
		"POST /cart/items":           {action: `App\Http\Controllers\CartItemController@store`, calls: []callSpec{{"erp.internal:8443", "GET /api/stock/*", "app/Services/ErpClient.php:41"}}},
		"DELETE /cart/items/{item}":  {action: `App\Http\Controllers\CartItemController@destroy`},
		"POST /cart/coupon":          {action: `App\Http\Controllers\CouponController@store`},
		"POST /checkout":             {action: `App\Http\Controllers\CheckoutController@store`, calls: []callSpec{{"maps.googleapis.com", "GET /maps/api/geocode/json", "app/Services/Geocoder.php:27"}, {"api.paystack.co", "POST /transaction/initialize", "app/Services/PaystackService.php:64"}}},
		"GET /orders/{order}":        {action: `App\Http\Controllers\OrderController@show`},
		"POST /login":                {action: `App\Http\Controllers\Auth\LoginController@store`, calls: []callSpec{{"smsc.hubtel.com", "POST /v1/messages/send", "app/Services/HubtelSms.php:33"}}},
		"GET /api/v1/stock/{sku}":    {action: `App\Http\Controllers\Api\StockController@show`},
		"POST /webhooks/paystack":    {action: `App\Http\Controllers\PaystackWebhookController@__invoke`},
		"GET /admin/reports/sales":   {action: `App\Http\Controllers\Admin\SalesReportController@index`},
		`App\Jobs\SyncInventoryItem`: {calls: []callSpec{{"erp.internal:8443", "PATCH /api/stock/*", "app/Services/ErpClient.php:58"}}},
	},
	{ // Billing Worker
		"GET /api/invoices":               {action: `App\Http\Controllers\InvoiceController@index`},
		"GET /api/invoices/{invoice}/pdf": {action: `App\Http\Controllers\InvoicePdfController@show`, calls: []callSpec{{"api.xero.com", "GET /api.xro/*/Contacts/*", "app/Services/XeroService.php:112"}}},
		"POST /api/subscriptions":         {action: `App\Http\Controllers\SubscriptionController@store`},
		"POST /webhooks/stripe":           {action: `App\Http\Controllers\StripeWebhookController@__invoke`},
		`App\Jobs\SyncInvoiceToXero`:      {calls: []callSpec{{"api.xero.com", "POST /api.xro/*/Invoices", "app/Services/XeroService.php:88"}}},
	},
	{ // Marketing Site
		"GET /":                          {action: "Closure"},
		"GET /pricing":                   {action: "Closure"},
		"GET /blog":                      {action: `App\Http\Controllers\BlogController@index`},
		"GET /blog/{post}":               {action: `App\Http\Controllers\BlogController@show`},
		"POST /newsletter":               {action: `App\Http\Controllers\NewsletterController@store`, calls: []callSpec{{"api.mailgun.net", "POST /v3/*/messages", "app/Services/Mailgun.php:29"}}},
		"GET {country}.example.com/":     {action: `App\Http\Controllers\CountryController@show`},
		`App\Jobs\SubscribeToNewsletter`: {calls: []callSpec{{"api.mailgun.net", "POST /v3/*/messages", "app/Services/Mailgun.php:29"}}},
	},
}

// execution is an example request, or a job run that gets a breakdown.
type execution struct {
	kind, name string
	id, at     string // what its slow queries and calls are reported with
	us         int64
	b          *store.TimeBreakdown
	linked     bool
}

// addBreakdowns says what the batch's examples and its slow and unsuccessful
// job runs spent their time on, as the SDK does. Slow queries and calls that
// fit in one become part of it, so their pages link to it.
func addBreakdowns(b *ingest.TelemetryBatch, pi int, rng *rand.Rand) {
	var list []*execution
	for i := range b.RequestSamples {
		s := &b.RequestSamples[i]
		e := &execution{kind: store.QueryInRequest, name: strings.TrimSpace(s.Method + " " + s.Route), id: s.CorrelationID, at: s.Timestamp, us: *s.DurationMs * 1000}
		e.breakdown(pi, rng)
		s.Breakdown = e.b
		list = append(list, e)
	}
	type jobKey struct {
		job  string
		slow bool
	}
	perJob := map[jobKey]bool{}
	for i := range b.Jobs {
		j := &b.Jobs[i]
		slow := j.Outcome == store.JobSucceeded
		if (slow && *j.DurationMs < slowMs) || perJob[jobKey{j.Job, slow}] {
			continue // one of each an hour, so that the server's daily cap leaves some for the evening
		}
		perJob[jobKey{j.Job, slow}] = true
		e := &execution{kind: store.QueryInJob, name: j.Job, id: j.ID, at: j.StartedAt, us: *j.DurationMs * 1000}
		e.breakdown(pi, rng)
		j.Breakdown = e.b
		list = append(list, e)
	}
	for i := range b.QuerySamples {
		s := &b.QuerySamples[i]
		for _, e := range list {
			if e.kind == s.SourceKind && e.name == s.Source && e.replace(func(p store.BreakdownPart) bool { return p.SQL == s.SQL }, *s.DurationUs, s.Times, 0) {
				s.CorrelationID, s.Timestamp = e.id, e.at
				break
			}
		}
	}
	for i := range b.OutgoingSamples {
		s := &b.OutgoingSamples[i]
		for _, w := range worksFor[pi] {
			for _, c := range w.calls {
				if c.host == s.Host && c.call == s.Method+" "+s.Path {
					s.Origin = c.origin
				}
			}
		}
		failed := int64(0)
		if slices.Contains([]string{store.OutgoingServerError, store.OutgoingTimedOut, store.OutgoingConnectionFailed}, s.Outcome) {
			failed = 1
		}
		for _, e := range list {
			if e.replace(func(p store.BreakdownPart) bool { return p.Host == s.Host && p.Method == s.Method && p.Path == s.Path }, *s.DurationMs*1000, 1, failed) {
				s.CorrelationID, s.Timestamp = e.id, e.at
				break
			}
		}
	}
	for _, e := range list {
		e.order()
		slices.SortStableFunc(e.b.Parts, func(x, y store.BreakdownPart) int {
			if x.Kind != y.Kind {
				return strings.Compare(y.Kind, x.Kind) // queries first
			}
			return int(y.Us - x.Us)
		})
	}
}

// breakdown gives the queries and calls their typical times, squeezed into
// the time there was.
func (e *execution) breakdown(pi int, rng *rand.Rand) {
	work := worksFor[pi][e.name]
	e.b = &store.TimeBreakdown{Action: work.action, Queries: new(int64), QueryUs: new(int64), Calls: new(int64), CallUs: new(int64)}
	around := func(us float64) int64 { return max(40, int64(us*math.Exp(rng.NormFloat64()*0.4))) }
	for _, src := range queriesFor[pi] {
		if src.kind != e.kind || src.name != e.name {
			continue
		}
		for _, q := range src.queries {
			p := store.BreakdownPart{Kind: store.PartQuery, Connection: q.connection, SQL: q.sql, Times: int64(max(1, q.perRun))}
			if p.Connection == "" {
				p.Connection = queryConnections[pi]
			}
			p.Us = around(q.us * float64(p.Times))
			if p.Us >= 5000 { // as the SDK
				p.Origin = q.origin
			}
			e.b.Parts = append(e.b.Parts, p)
		}
	}
	for _, c := range work.calls {
		method, path, _ := strings.Cut(c.call, " ")
		for _, o := range outgoingFor[pi] {
			if o.host == c.host {
				e.b.Parts = append(e.b.Parts, store.BreakdownPart{Kind: store.PartCall, Method: method, Host: c.host, Path: path, Times: 1, Us: around(o.durationMs) * 1000, Origin: c.origin})
			}
		}
	}
	e.total()
	if spent, room := *e.b.QueryUs+*e.b.CallUs, e.us*9/10; spent > room {
		for i := range e.b.Parts {
			e.b.Parts[i].Us = e.b.Parts[i].Us * room / spent
		}
		e.total()
	}
}

// order says when each part started: what is read first, then the calls, then
// what is written, with the app's own code spread between them.
func (e *execution) order() {
	phase := func(p store.BreakdownPart) int {
		switch {
		case p.Kind == store.PartCall:
			return 1
		case strings.HasPrefix(p.SQL, "select"):
			return 0
		}
		return 2
	}
	slices.SortStableFunc(e.b.Parts, func(x, y store.BreakdownPart) int { return phase(x) - phase(y) })
	gap := (e.us - *e.b.QueryUs - *e.b.CallUs) / int64(len(e.b.Parts)+1)
	at := int64(0)
	for i := range e.b.Parts {
		start := at
		e.b.Parts[i].StartUs = &start
		at += e.b.Parts[i].Us + gap
	}
}

// total adds up the parts. All of them are listed: no demo source has more
// than the SDK sends.
func (e *execution) total() {
	*e.b.Queries, *e.b.QueryUs, *e.b.Calls, *e.b.CallUs = 0, 0, 0, 0
	for _, p := range e.b.Parts {
		if p.Kind == store.PartQuery {
			*e.b.Queries += p.Times
			*e.b.QueryUs += p.Us
		} else {
			*e.b.Calls += p.Times
			*e.b.CallUs += p.Us
		}
	}
}

// replace makes a slow query or call the part it matches, if it fits in the
// time there was. Each execution takes one.
func (e *execution) replace(match func(store.BreakdownPart) bool, us, times, failed int64) bool {
	i := slices.IndexFunc(e.b.Parts, match)
	if e.linked || i < 0 || *e.b.QueryUs+*e.b.CallUs-e.b.Parts[i].Us+us > e.us {
		return false
	}
	p := &e.b.Parts[i]
	p.Us, p.Times, p.Failed, e.linked = us, times, failed, true
	if us < 5000 && p.Kind == store.PartQuery {
		p.Origin = ""
	}
	e.total()
	return true
}
