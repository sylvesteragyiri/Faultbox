package main

import (
	"math"
	"math/rand/v2"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// querySpec is one statement a request, job or command runs.
type querySpec struct {
	sql        string
	connection string  // "" is the project's default
	us         float64 // typical time in microseconds
	perRun     int     // how often each run needs it; 0 is once
	origin     string  // where in the app, for examples
	loop       bool    // an N+1: perRun is an average, once per row
}

// querySourceSpec is what one route, job or command asks the database.
// Its rate is that of the route or job in requestsFor and telemetryFor.
type querySourceSpec struct {
	kind, name string
	perHour    float64 // only for commands
	queries    []querySpec
}

// queryConnections are the projects' default connections, in their order.
var queryConnections = []string{"mysql", "pgsql", "mysql"}

const (
	userByID = "select * from `users` where `id` = ? limit ?"
	userAuth = "app/Http/Middleware/Authenticate.php:28"
)

// queriesFor follows the order of projects.
var queriesFor = [][]querySourceSpec{
	{ // Shop API: a slow search, a report and an N+1 on the orders page
		{kind: "request", name: "GET /", queries: []querySpec{
			{sql: "select * from `banners` where `active` = ? order by `position` asc", us: 420},
			{sql: "select * from `products` where `featured` = ? and `products`.`deleted_at` is null order by `created_at` desc limit ?", us: 2600},
		}},
		{kind: "request", name: "GET /products", queries: []querySpec{
			{sql: "select count(*) as aggregate from `products` where `category_id` = ? and `products`.`deleted_at` is null", us: 3800},
			{sql: "select * from `products` where `category_id` = ? and `products`.`deleted_at` is null order by `name` asc limit ? offset ?", us: 5200, origin: "app/Http/Controllers/ProductController.php:34"},
			{sql: "select * from `images` where `images`.`product_id` in (?)", us: 900},
		}},
		{kind: "request", name: "GET /products/{slug}", queries: []querySpec{
			{sql: "select * from `products` where `slug` = ? and `products`.`deleted_at` is null limit ?", us: 610, origin: "app/Repositories/ProductRepository.php:58"},
			{sql: "select * from `images` where `images`.`product_id` = ? and `images`.`product_id` is not null", us: 480},
			{sql: "select avg(`rating`) as aggregate from `reviews` where `product_id` = ?", us: 1900},
		}},
		{kind: "request", name: "GET /search", queries: []querySpec{
			{sql: "select * from `products` where (`name` like ? or `description` like ?) and `products`.`deleted_at` is null order by `sales_count` desc limit ?", us: 210_000, origin: "app/Search/DatabaseSearch.php:47"},
		}},
		{kind: "request", name: "GET /cart", queries: []querySpec{
			{sql: userByID, us: 310, origin: userAuth},
			{sql: "select * from `cart_items` where `cart_items`.`cart_id` = ? and `cart_items`.`cart_id` is not null", us: 520},
		}},
		{kind: "request", name: "POST /checkout", queries: []querySpec{
			{sql: userByID, us: 310, origin: userAuth},
			{sql: "select * from `products` where `id` = ? limit ? for update", us: 1400, perRun: 3, origin: "app/Actions/PlaceOrder.php:52"},
			{sql: "insert into `orders` (`user_id`, `total`, `status`, `updated_at`, `created_at`) values (?)", us: 2300},
			{sql: "insert into `order_items` (`order_id`, `product_id`, `quantity`, `price`) values (?)", us: 1800},
			{sql: "update `products` set `stock` = `stock` - ?, `products`.`updated_at` = ? where `id` = ?", us: 9500, perRun: 3, origin: "app/Actions/PlaceOrder.php:61"},
		}},
		{kind: "request", name: "GET /orders/{order}", queries: []querySpec{
			{sql: userByID, us: 310, origin: userAuth},
			{sql: "select * from `orders` where `id` = ? limit ?", us: 400},
			{sql: "select * from `order_items` where `order_items`.`order_id` = ? and `order_items`.`order_id` is not null", us: 650},
			{sql: "select * from `products` where `products`.`id` = ? limit ?", us: 380, perRun: 14, loop: true, origin: "resources/views/orders/show.blade.php"},
		}},
		{kind: "request", name: "GET /api/v1/stock/{sku}", queries: []querySpec{
			{sql: "select `stock` from `products` where `sku` = ? limit ?", connection: "mysql::read", us: 340},
		}},
		{kind: "request", name: "GET /admin/reports/sales", queries: []querySpec{
			{sql: "select date(`created_at`) as day, sum(`total`) as revenue, count(*) as orders from `orders` where `created_at` >= ? and `status` != ? group by `day` order by `day` asc",
				connection: "mysql::read", us: 3_400_000, origin: "app/Reports/SalesReport.php:73"},
			{sql: "select `name` from `users` where `users`.`id` = ? limit ?", us: 290, perRun: 180, loop: true, origin: "app/Reports/SalesReport.php:91"},
		}},
		{kind: "job", name: `App\Listeners\UpdateSearchIndex`, queries: []querySpec{
			{sql: "select * from `products` where `products`.`id` = ? limit ?", us: 380},
			{sql: "update `product_search` set `document` = ? where `product_id` = ?", us: 7800},
		}},
		{kind: "job", name: `App\Jobs\SyncInventoryItem`, queries: []querySpec{
			{sql: "select * from `products` where `sku` = ? limit ?", us: 350},
			{sql: "update `products` set `stock` = ?, `products`.`updated_at` = ? where `id` = ?", us: 2100},
		}},
		{kind: "job", name: `App\Jobs\GenerateInvoicePdf`, queries: []querySpec{
			{sql: "select * from `orders` where `id` = ? limit ?", us: 400},
			{sql: "select * from `order_items` where `order_items`.`order_id` = ? and `order_items`.`order_id` is not null", us: 650},
		}},
		{kind: "command", name: "app:sync-inventory", perHour: 1, queries: []querySpec{
			{sql: "select `id`, `sku` from `products` where `id` > ? order by `id` asc limit ?", us: 6200, perRun: 12},
			{sql: "select * from `suppliers` where `suppliers`.`id` = ? limit ?", us: 330, perRun: 240, loop: true, origin: "app/Console/Commands/SyncInventory.php:66"},
		}},
	},
	{ // Billing Worker
		{kind: "request", name: "GET /api/invoices", queries: []querySpec{
			{sql: `select * from "invoices" where "customer_id" = ? order by "issued_at" desc limit ?`, us: 2900},
			{sql: `select * from "customers" where "customers"."id" = ? limit ?`, us: 270, perRun: 25, loop: true, origin: "app/Http/Resources/InvoiceResource.php:19"},
		}},
		{kind: "request", name: "POST /webhooks/stripe", queries: []querySpec{
			{sql: `select exists(select * from "webhook_events" where "stripe_id" = ?) as "exists"`, us: 480},
			{sql: `insert into "webhook_events" ("stripe_id", "type", "received_at") values (?)`, us: 1300},
		}},
		{kind: "job", name: `App\Jobs\ChargeSubscription`, queries: []querySpec{
			{sql: `select * from "subscriptions" where "id" = ? limit ? for update`, us: 900},
			{sql: `insert into "payments" ("subscription_id", "amount", "status", "created_at") values (?) returning "id"`, us: 1700},
			{sql: `update "subscriptions" set "renews_at" = ?, "updated_at" = ? where "id" = ?`, us: 1500},
		}},
		{kind: "job", name: `App\Jobs\SyncInvoiceToXero`, queries: []querySpec{
			{sql: `select * from "invoices" where "id" = ? limit ?`, us: 350},
			{sql: `update "invoices" set "xero_id" = ?, "updated_at" = ? where "id" = ?`, us: 1400},
		}},
		{kind: "command", name: "billing:reconcile", perHour: 1, queries: []querySpec{
			{sql: `select "invoices"."id", sum("payments"."amount") as "paid" from "invoices" left join "payments" on "payments"."invoice_id" = "invoices"."id" where "invoices"."settled_at" is null group by "invoices"."id" having sum("payments"."amount") >= "invoices"."total"`,
				us: 1_250_000, origin: "app/Services/Billing/Reconciler.php:38"},
			{sql: `update "invoices" set "settled_at" = ? where "id" in (?)`, us: 22_000},
		}},
	},
	{ // Marketing Site
		{kind: "request", name: "GET /blog", queries: []querySpec{
			{sql: "select count(*) as aggregate from `posts` where `published_at` <= ?", us: 700},
			{sql: "select * from `posts` where `published_at` <= ? order by `published_at` desc limit ? offset ?", us: 1500},
			{sql: "select * from `authors` where `authors`.`id` = ? limit ?", us: 260, perRun: 12, loop: true, origin: "resources/views/components/blog-card.blade.php"},
		}},
		{kind: "request", name: "GET /blog/{post}", queries: []querySpec{
			{sql: "select * from `posts` where `slug` = ? limit ?", us: 540},
			{sql: "update `posts` set `views` = `views` + ? where `id` = ?", us: 1900},
		}},
		{kind: "job", name: `App\Jobs\SubscribeToNewsletter`, queries: []querySpec{
			{sql: "insert into `subscribers` (`email`, `source`, `created_at`) values (?) on duplicate key update `source` = values(`source`)", us: 1600},
		}},
	},
}

// The SDK's defaults (config/faultbox.php).
const (
	slowQueryUs   = 100_000
	repeatedAfter = 10
)

// perHourOf finds the rate of a query source in the other demo data.
func (s querySourceSpec) perHourOf(pi int) float64 {
	switch s.kind {
	case store.QueryInRequest:
		for _, r := range requestsFor[pi] {
			if r.route == s.name {
				return r.perHour
			}
		}
	case store.QueryInJob:
		for _, j := range telemetryFor[pi].jobs {
			if j.job == s.name {
				return j.perHour
			}
		}
	}
	return s.perHour
}

// addQueries totals one hour of queries per statement, minute and source, as
// the SDK does, and keeps slow and repeated ones as examples. A quarter of
// the N+1s' runs have few enough rows not to count as one.
func addQueries(b *ingest.TelemetryBatch, pi int, sources []querySourceSpec, rng *rand.Rand, hour, now time.Time, load float64) {
	span := min(time.Hour, now.Sub(hour)) // an hour still going has fewer
	if span <= 0 {
		return
	}
	type key struct{ connection, sql string }
	var (
		order   []key
		totals  = map[key]*ingest.QueryItem{}
		minutes = map[string]*[60]ingest.QueryCounts{}
		conns   []string
		stamp   = func(t time.Time) string { return t.Format(time.RFC3339Nano) }
	)
	for _, s := range sources {
		runs := poisson(rng, s.perHourOf(pi)*load*span.Hours())
		if s.kind == store.QueryInCommand {
			runs = int(s.perHour) // on the schedule, whatever the traffic
		}
		if runs == 0 {
			continue
		}
		src := ingest.QuerySourceItem{Timestamp: stamp(hour), Kind: s.kind, Name: s.name, Runs: int64(runs)}
		kept := map[string]int{}
		for range runs {
			at := hour.Add(time.Duration(rng.Int64N(int64(span))))
			var inRun int64
			for _, q := range s.queries {
				k := key{q.connection, q.sql}
				if k.connection == "" {
					k.connection = queryConnections[pi]
				}
				it := totals[k]
				if it == nil {
					it = &ingest.QueryItem{Timestamp: stamp(hour), Connection: k.connection, SQL: k.sql, QueryCounts: emptyQueryCounts()}
					totals[k], order = it, append(order, k)
				}
				perMinute := minutes[k.connection]
				if perMinute == nil {
					perMinute = &[60]ingest.QueryCounts{}
					for i := range perMinute {
						perMinute[i] = emptyQueryCounts()
					}
					minutes[k.connection], conns = perMinute, append(conns, k.connection)
				}
				n := max(1, q.perRun)
				if q.loop {
					n = max(1, int(float64(n)*(0.4+1.2*rng.Float64())))
				}
				var spent int64
				for range n {
					us := max(40, int64(q.us*math.Exp(rng.NormFloat64()*0.55)))
					spent += us
					countQuery(&it.QueryCounts, us)
					countQuery(&perMinute[int(at.Sub(hour)/time.Minute)], us)
					if us >= slowQueryUs && kept[q.sql] < 1 {
						kept[q.sql]++
						b.QuerySamples = append(b.QuerySamples, ingest.QuerySample{
							Timestamp: stamp(at), Kind: store.QuerySlow, Connection: k.connection, SQL: q.sql, DurationUs: &us, Times: 1,
							Origin: q.origin, SourceKind: s.kind, Source: s.name, CorrelationID: correlationFor(s.kind),
						})
					}
				}
				inRun += int64(n)
				src.TotalUs += spent
				if q.loop && n >= repeatedAfter {
					it.Repeated++
					it.MaxRepeats = max(it.MaxRepeats, int64(n))
					if kept[q.sql] < 1 {
						kept[q.sql]++
						b.QuerySamples = append(b.QuerySamples, ingest.QuerySample{
							Timestamp: stamp(at), Kind: store.QueryRepeated, Connection: k.connection, SQL: q.sql, DurationUs: &spent, Times: int64(n),
							Origin: q.origin, SourceKind: s.kind, Source: s.name, CorrelationID: correlationFor(s.kind),
						})
					}
				}
			}
			src.Queries += inRun
			src.MaxQueries = max(src.MaxQueries, inRun)
		}
		b.QuerySources = append(b.QuerySources, src)
	}
	for _, k := range order {
		b.Queries = append(b.Queries, *totals[k])
	}
	// Totals per minute are only kept for a while, as for requests.
	if now.Sub(hour) > store.DefaultShortRetentionHours*time.Hour {
		return
	}
	for _, c := range conns {
		for i, counts := range minutes[c] {
			if counts.Count > 0 {
				b.QueryMinutes = append(b.QueryMinutes, ingest.QueryMinute{Timestamp: stamp(hour.Add(time.Duration(i) * time.Minute)), Connection: c, QueryCounts: counts})
			}
		}
	}
}

// correlationFor is an ID for a request; jobs get theirs in addBreakdowns and
// commands have none.
func correlationFor(kind string) string {
	if kind == store.QueryInRequest {
		return newUUID()
	}
	return ""
}

func emptyQueryCounts() ingest.QueryCounts {
	return ingest.QueryCounts{Buckets: make([]int64, len(store.QueryBucketBounds)+1)}
}

func countQuery(c *ingest.QueryCounts, us int64) {
	c.Count++
	c.TotalUs += us
	c.MaxUs = max(c.MaxUs, us)
	bucket := 0
	for bucket < len(store.QueryBucketBounds) && us > store.QueryBucketBounds[bucket] {
		bucket++
	}
	c.Buckets[bucket]++
}
