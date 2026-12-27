package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	mrand "math/rand/v2"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/grouping"
	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// The D15 reference workload (docs/product/decisions.md).
const (
	projectCount     = 10
	fingerprintCount = 500
	frameCount       = 50
	maxBodyBytes     = 256 << 10 // the server's default FAULTBOX_MAX_EVENT_KB
)

var environments = []string{"production", "staging"}

var exceptionTypes = []string{
	`Illuminate\Database\QueryException`, `ErrorException`, `TypeError`, `RuntimeException`,
	`Illuminate\Database\Eloquent\ModelNotFoundException`, `GuzzleHttp\Exception\ConnectException`,
	`App\Exceptions\PaymentFailed`, `LogicException`,
}

// generator makes events, and batches of outgoing calls and requests. It isn't safe for concurrent use.
type generator struct {
	rng  *mrand.Rand
	zipf *mrand.Zipf
}

func newGenerator(seed uint64) *generator {
	rng := mrand.New(mrand.NewPCG(seed, 15)) //nolint:gosec // G404: reproducible load, not a secret
	return &generator{rng: rng, zipf: mrand.NewZipf(rng, 1.1, 1, fingerprintCount-1)}
}

// event is one request body, with the project and endpoint it belongs to.
type event struct {
	project int // index, not an ID
	kind    string
	body    ingest.Payload
}

// event picks one of fingerprintCount issues, a few of them common and most
// of them rare, and returns an occurrence of it. A tenth of the events are
// queue failures.
func (g *generator) event(at time.Time) event {
	k := int(g.zipf.Uint64()) //nolint:gosec // G115: below fingerprintCount
	ev := event{project: k % projectCount, kind: ingest.KindException}
	ev.body = ingest.Payload{
		EventID:       newUUID(),
		Timestamp:     at.UTC().Format(time.RFC3339Nano),
		Level:         "error",
		Environment:   environments[min(g.rng.IntN(5)/4, 1)],
		Release:       fmt.Sprintf("2026.12.%d", g.rng.IntN(5)),
		CorrelationID: newUUID(),
		User:          mustJSON(map[string]any{"id": g.rng.IntN(90_000), "role": "customer"}),
	}
	frames, contextBytes := frameCount, 9_000+g.rng.IntN(4_000)
	switch roll := g.rng.IntN(1000); {
	case roll < 3: // runaway recursion, close to the largest accepted body
		frames, contextBytes = 1150, 28_000
	case roll < 13:
		frames, contextBytes = 350, 28_000
	}
	ev.body.Exception = &ingest.Exception{
		Type:    exceptionTypes[k%len(exceptionTypes)],
		Message: fmt.Sprintf("Handler failed while processing order %d for customer %d", g.rng.IntN(1e6), g.rng.IntN(1e5)),
		Frames:  stackFrames(k, frames),
	}
	ev.body.Context = g.context(contextBytes)
	if g.rng.IntN(10) == 0 {
		ev.kind = ingest.KindQueueFailure
		attempts, tries := 3, 3
		ev.body.Job = &ingest.Job{
			Name: fmt.Sprintf(`App\Jobs\ProcessOrder%d`, k%50), ID: newUUID(), Queue: "default", Connection: "redis",
			Attempts: &attempts, MaxTries: &tries, Kind: ingest.JobTerminal,
			Payload: mustJSON(map[string]any{"order_id": g.rng.IntN(1e6), "notify": true}),
		}
		return ev
	}
	status := 500
	ev.body.Request = &ingest.Request{
		URL: fmt.Sprintf("https://shop.example.com/orders/%d/items", g.rng.IntN(1e6)), Method: "POST",
		Route: fmt.Sprintf("orders.section%d.store", k%60), StatusCode: &status,
		Headers: map[string]string{"Accept": "application/json", "Content-Type": "application/json", "User-Agent": "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36"},
	}
	return ev
}

// marker is an event that nothing else looks like, used to see when the
// server has stored everything queued before it.
func (g *generator) marker(exceptionType string, at time.Time) event {
	ev := g.event(at)
	ev.project, ev.kind, ev.body.Job = 0, ingest.KindException, nil
	ev.body.Environment = environments[0]
	ev.body.Exception.Type = exceptionType
	return ev
}

// stackFrames is a Laravel-shaped trace: a few app frames that tell the
// issues apart, and the framework around them.
func stackFrames(k, n int) []grouping.Frame {
	frames := make([]grouping.Frame, n)
	for i := range frames {
		inApp := i < 4 || i%12 == 0
		if inApp {
			frames[i] = grouping.Frame{
				File: fmt.Sprintf("/var/www/app/Services/Orders/Handler%dStep%d.php", k, i), Line: 20 + i*7,
				Class: fmt.Sprintf(`App\Services\Orders\Handler%dStep%d`, k, i), Function: "handle", InApp: &inApp,
			}
			continue
		}
		frames[i] = grouping.Frame{
			File: fmt.Sprintf("/var/www/vendor/laravel/framework/src/Illuminate/Pipeline/Pipeline%d.php", i%30), Line: 100 + i,
			Class: `Illuminate\Pipeline\Pipeline`, Function: `Illuminate\Pipeline\{closure}`, InApp: &inApp,
		}
	}
	return frames
}

// context is about n bytes of the queries and log lines that led up to the error.
func (g *generator) context(n int) json.RawMessage {
	var crumbs []map[string]any
	for size := 0; size < n; {
		c := map[string]any{
			"type": "query", "ms": g.rng.IntN(90), "connection": "mysql",
			"sql": fmt.Sprintf("select `id`, `status`, `total`, `customer_id` from `orders_%d` where `customer_id` = ? and `status` in (?, ?, ?) order by `created_at` desc limit %d",
				g.rng.IntN(40), 10+g.rng.IntN(90)),
		}
		crumbs = append(crumbs, c)
		size += 230
	}
	return mustJSON(map[string]any{"breadcrumbs": crumbs, "server": "web-" + fmt.Sprint(g.rng.IntN(4))})
}

// outgoingHost names the i-th host an app calls.
func outgoingHost(i int) string { return fmt.Sprintf("api%d.partner.example.com", i) }

// outgoing is one app's minute of calls to every host, as the SDK sends it:
// totals for the current 5 minutes, and a few of the slow and failed calls.
func (g *generator) outgoing(env string, at time.Time, hosts, samples int) ingest.TelemetryBatch {
	b := ingest.TelemetryBatch{BatchID: newUUID(), Environment: env, Release: "2026.12.4"}
	period := at.UTC().Truncate(store.OutgoingPeriod).Format(time.RFC3339Nano)
	for h := range hosts {
		it := ingest.OutgoingItem{Timestamp: period, Host: outgoingHost(h), Buckets: make([]int64, len(store.JobBucketBounds)+1)}
		bucket := 4 + h%5
		it.OK = 10 + g.rng.Int64N(40)
		if h%9 == 0 {
			it.ServerError = 1 + g.rng.Int64N(2)
		}
		calls := it.OK + it.ServerError
		it.Buckets[bucket] = calls
		it.MaxMs = store.JobBucketBounds[bucket]
		it.TotalMs = it.MaxMs * (calls + 1) / 2
		b.Outgoing = append(b.Outgoing, it)
	}
	for range min(samples, hosts*5) {
		status, ms := 503, 900+g.rng.Int64N(5000)
		s := ingest.OutgoingSample{
			Timestamp: at.UTC().Format(time.RFC3339Nano), Method: "POST", Host: outgoingHost(g.rng.IntN(hosts)),
			Path: "/v1/customers/*/orders", Status: &status, Outcome: store.OutgoingServerError, DurationMs: &ms, CorrelationID: newUUID(),
		}
		if g.rng.IntN(2) == 0 {
			status, s.Outcome = 200, store.OutgoingOK
			ms += 1000
		}
		b.OutgoingSamples = append(b.OutgoingSamples, s)
	}
	return b
}

// The SDK sends at most routesPerBatch routes a batch; a project with
// requests has appServers servers that each report on their own.
const (
	routesPerBatch   = 250
	examplesPerBatch = 20
	appServers       = 3
)

// requestRoute names the i-th route an app answers.
func requestRoute(i int) string { return fmt.Sprintf("/admin/section%d/{record}/edit", i) }

// requests is what one app server that answered every one of its routes
// since its last report sends: totals per route for the hour, the whole app's
// for the minute, and up to 60 examples, in batches of their own as their
// breakdowns make them large.
func (g *generator) requests(env string, at time.Time, routes int) []ingest.TelemetryBatch {
	at = at.UTC()
	hour, exact := at.Truncate(time.Hour).Format(time.RFC3339Nano), at.Format(time.RFC3339Nano)
	minute := ingest.RequestMinute{Timestamp: at.Truncate(time.Minute).Format(time.RFC3339Nano)}
	minute.Buckets = make([]int64, len(store.JobBucketBounds)+1)
	var batches []ingest.TelemetryBatch
	for from := 0; from < routes; from += routesPerBatch {
		b := ingest.TelemetryBatch{BatchID: newUUID(), Environment: env, Release: "2026.12.4"}
		for i := from; i < min(from+routesPerBatch, routes); i++ {
			it := ingest.RequestItem{Timestamp: hour, Method: "GET", Route: requestRoute(i)}
			it.Buckets = make([]int64, len(store.JobBucketBounds)+1)
			bucket := 3 + i%6
			it.OK = 1 + g.rng.Int64N(10)
			if i%20 == 0 {
				it.ServerError = 1
			}
			n := it.OK + it.ServerError
			it.Buckets[bucket] = n
			it.MaxMs = store.JobBucketBounds[bucket]
			it.TotalMs = it.MaxMs * (n + 1) / 2
			b.Requests = append(b.Requests, it)

			minute.OK += it.OK
			minute.ServerError += it.ServerError
			minute.Buckets[bucket] += n
			minute.TotalMs += it.TotalMs
			minute.MaxMs = max(minute.MaxMs, it.MaxMs)
		}
		batches = append(batches, b)
	}
	batches[0].RequestMinutes = []ingest.RequestMinute{minute}
	for i := range min(60, routes) {
		if i%examplesPerBatch == 0 {
			batches = append(batches, ingest.TelemetryBatch{BatchID: newUUID(), Environment: env, Release: "2026.12.4"})
		}
		b := &batches[len(batches)-1]
		ms := 1000 + g.rng.Int64N(5000)
		s := ingest.RequestSample{
			Timestamp: exact, Method: "GET", Route: requestRoute(g.rng.IntN(routes)), Status: 500,
			Kind: store.RequestFailed, DurationMs: &ms, CorrelationID: newUUID(), Breakdown: exampleBreakdown(ms),
		}
		if g.rng.IntN(2) == 0 {
			s.Status, s.Kind = 200, store.RequestSlow
		}
		b.RequestSamples = append(b.RequestSamples, s)
	}
	return batches
}

// exampleBreakdown fills a request of ms with five queries and five calls,
// the most the SDK lists.
func exampleBreakdown(ms int64) *store.TimeBreakdown {
	n, us := int64(40), ms*400 // two fifths each
	b := &store.TimeBreakdown{Action: `App\Http\Controllers\OrderController@show`, Queries: &n, QueryUs: &us, Calls: &n, CallUs: &us}
	for i := range 5 {
		b.Parts = append(b.Parts,
			store.BreakdownPart{Kind: store.PartQuery, Connection: "mysql", SQL: fmt.Sprintf("select * from `orders` inner join `customers` on `customers`.`id` = `orders`.`customer_id` where `orders`.`column_%c` = ? order by `orders`.`created_at` desc limit ?", 'a'+i), Times: 8, Us: us / 5, StartUs: &us, Origin: "app/Http/Controllers/OrderController.php:42"},
			store.BreakdownPart{Kind: store.PartCall, Method: "GET", Host: fmt.Sprintf("service%d.example.com", i), Path: "/v1/orders/*", Times: 8, Us: us / 5, StartUs: &us, Origin: "app/Services/OrderService.php:88"})
	}
	return b
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only called with literals above
	}
	return b
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// endpoint is the API path for an event kind.
func endpoint(kind string) string {
	if strings.EqualFold(kind, ingest.KindQueueFailure) {
		return "/api/v1/queue-failures"
	}
	return "/api/v1/events"
}
