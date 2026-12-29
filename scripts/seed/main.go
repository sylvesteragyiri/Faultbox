// Command seed fills a local Faultbox database with realistic demo data for
// working on the dashboard. It runs every event through the real ingest
// pipeline (Decode, Validate, Queue, Processor), so grouping, culprits,
// scrubbing and queue failures behave exactly as live traffic would. The only
// difference is that each event is validated against its own backdated
// clock, which lets the data span weeks instead of the API's 24 hours.
//
//	go run ./scripts/seed                    # data/faultbox.db, ~1,500 events over 28 days
//	go run ./scripts/seed -events 5000 -days 14
//	go run ./scripts/seed -db path/to/other.db
//	go run ./scripts/seed -events 0          # telemetry only
//	go run ./scripts/seed -telemetry=false   # events only
//	go run ./scripts/seed -jobs-only         # queue job runs only, e.g. on a database seeded before them
//	go run ./scripts/seed -requests-only     # requests only, likewise
//	go run ./scripts/seed -long-tables-only  # many quiet names for the Shop API, so every table has pages, likewise
//	go run ./scripts/seed -queries-only      # database queries only, likewise
//	go run ./scripts/seed -breakdowns-only -days 2 # examples and job runs that say where their time went, likewise
//	go run ./scripts/seed -schedule-only     # scheduled tasks only, likewise
//	go run ./scripts/seed -octane-only       # Octane workers only, likewise
//	go run ./scripts/seed -queues-only       # queue sizes only, likewise
//	go run ./scripts/seed -workers-only      # queue workers only, likewise
//	go run ./scripts/seed -octane-only -live # and keep reporting every minute, until Ctrl+C
//	go run ./scripts/seed -redis-only        # demo Redis servers, never added otherwise (redis.go)
//	go run ./scripts/seed -postgres-only     # demo PostgreSQL servers and the one at FAULTBOX_SEED_POSTGRES_URL, likewise (postgres.go)
//	go run ./scripts/seed -typesense-only    # demo Typesense servers and the one at FAULTBOX_SEED_TYPESENSE_URL, likewise (typesense.go)
//
// Besides events, it adds telemetry for the same projects and days: Laravel
// notifications, mail, artisan command runs, cache totals and queue job runs
// (successful ones included, with retries, timeouts and queue waits),
// outgoing calls, the requests the apps answered per route and the database
// queries they ran (queries.go), one batch per project and hour, with a short incident in each of the first two projects
// (telemetry.go). -telemetry-scale multiplies its volume. Each project also
// has a schedule (schedule.go) and reports how many jobs wait in its queues
// (queues.go) and which workers run (workers.go), and the Shop API reports its Octane workers (octane.go).
//
// It is safe to run while the server is up (SQLite WAL). Running it again
// reuses the demo projects and adds more events.
package main

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// project is a demo project and the environments it accepts.
type project struct {
	name string
	envs []string
	id   int64
}

// shape is how an issue's events spread over the seeded period.
type shape int

const (
	steady   shape = iota // roughly even, every day
	growing               // more events toward today
	spike                 // a burst a few days ago, quiet since
	newToday              // first seen in the last day
	stopped               // happened in the first half, then stopped
)

// issue is one demo issue: a payload template, its project and traffic.
type issue struct {
	fixture string          // base fixture in tests/fixtures/laravel
	project int             // index into projects
	weight  float64         // share of all events
	shape   shape           //
	status  string          // final status to set ("" keeps unresolved)
	edit    func(m payload) // changes that make it a distinct issue
	kind    string          // ingest.KindException or ingest.KindQueueFailure
	route   string          // the route in requestsFor that fails with it, if any
	tmpl    payload         // loaded template
	id      int64           // issue ID once stored
}

type payload = map[string]any

var projects = []*project{
	{name: "Shop API", envs: []string{"production", "staging"}},
	{name: "Billing Worker", envs: []string{"production"}},
	{name: "Marketing Site"}, // accepts any environment
}

// releases from oldest to newest; events get the release live at their time.
var releases = []string{"2026.10.3", "2026.10.4", "2026.11.0", "2026.11.1"}

func issues() []*issue {
	return []*issue{
		// Shop API
		{fixture: "type_error", project: 0, weight: 9, shape: growing},
		{fixture: "undefined_array_key", project: 0, weight: 6, shape: steady, route: "POST /checkout"},
		{fixture: "model_not_found", project: 0, weight: 12, shape: steady},
		{fixture: "unique_violation", project: 0, weight: 4, shape: spike, status: store.IssueResolved},
		{fixture: "type_error", project: 0, weight: 2, shape: newToday, edit: func(m payload) {
			setException(m, "Illuminate\\Validation\\ValidationException", "The coupon code field must be a string.",
				"App\\Http\\Controllers\\CouponController", "apply", "app/Http/Controllers/CouponController.php", 31)
			setRequest(m, "POST", "https://shop.example.com/cart/coupon", "cart.coupon", 422)
		}},
		{fixture: "model_not_found", project: 0, weight: 3, shape: stopped, status: store.IssueIgnored, edit: func(m payload) {
			setException(m, "Symfony\\Component\\HttpKernel\\Exception\\NotFoundHttpException", "The route wp-login.php could not be found.",
				"Illuminate\\Routing\\RouteCollection", "match", "vendor/laravel/framework/src/Illuminate/Routing/RouteCollection.php", 45)
			setRequest(m, "GET", "https://shop.example.com/wp-login.php", "", 404)
		}},
		{fixture: "type_error", project: 0, weight: 5, shape: growing, route: "GET /products/{slug}", edit: func(m payload) {
			setException(m, "Illuminate\\Database\\QueryException",
				"SQLSTATE[HY000] [2002] Connection refused (Connection: mysql, SQL: select * from `products` where `slug` = summer-sale limit 1)",
				"App\\Repositories\\ProductRepository", "findBySlug", "app/Repositories/ProductRepository.php", 58)
			setRequest(m, "GET", "https://shop.example.com/products/summer-sale", "products.show", 500)
		}},

		// Billing Worker (queue jobs)
		{fixture: "job_timeout", project: 1, weight: 8, shape: spike, kind: ingest.KindQueueFailure},
		{fixture: "max_attempts", project: 1, weight: 5, shape: steady, kind: ingest.KindQueueFailure},
		{fixture: "job_timeout", project: 1, weight: 4, shape: growing, kind: ingest.KindQueueFailure, edit: func(m payload) {
			setException(m, "Stripe\\Exception\\CardException", "Your card was declined.",
				"App\\Services\\Billing\\ChargeCustomer", "charge", "app/Services/Billing/ChargeCustomer.php", 64)
			setJob(m, "App\\Jobs\\ChargeSubscription", "billing")
		}},
		{fixture: "job_timeout", project: 1, weight: 2, shape: newToday, kind: ingest.KindQueueFailure, edit: func(m payload) {
			setException(m, "Illuminate\\Mail\\Transport\\TransportException", "Expected response code 250 but got code \"421\", with message \"421 Too many connections\"",
				"App\\Mail\\InvoicePaid", "send", "app/Mail/InvoicePaid.php", 27)
			setJob(m, "App\\Jobs\\SendInvoiceEmail", "mail")
		}},
		{fixture: "undefined_array_key", project: 1, weight: 3, shape: stopped, status: store.IssueResolved, edit: func(m payload) {
			setException(m, "DivisionByZeroError", "Division by zero",
				"App\\Services\\Billing\\ProrationCalculator", "dailyRate", "app/Services/Billing/ProrationCalculator.php", 22)
			delete(m, "request")
		}},

		// Marketing Site
		{fixture: "undefined_array_key", project: 2, weight: 3, shape: steady, route: "GET /blog/{post}", edit: func(m payload) {
			setException(m, "ErrorException", "Attempt to read property \"title\" on null",
				"App\\View\\Components\\BlogCard", "render", "app/View/Components/BlogCard.php", 19)
			setRequest(m, "GET", "https://example.com/blog/launch-week", "blog.show", 500)
		}},
		{fixture: "model_not_found", project: 2, weight: 2, shape: spike, edit: func(m payload) {
			setException(m, "Illuminate\\Http\\Client\\ConnectionException", "cURL error 6: Could not resolve host: api.newsletter.example",
				"App\\Actions\\SubscribeToNewsletter", "handle", "app/Actions/SubscribeToNewsletter.php", 40)
			setRequest(m, "POST", "https://example.com/newsletter", "newsletter.subscribe", 500)
		}},
	}
}

func main() {
	defaultDB := os.Getenv("FAULTBOX_DATABASE_PATH")
	if defaultDB == "" {
		defaultDB = "data/faultbox.db"
	}
	dbPath := flag.String("db", defaultDB, "database file")
	total := flag.Int("events", 1500, "number of events to add")
	days := flag.Int("days", 28, "spread events over this many days (keep under the retention period)")
	fixtures := flag.String("fixtures", "tests/fixtures/laravel", "directory of Laravel event fixtures")
	telemetry := flag.Bool("telemetry", true, "also seed notifications, mail, commands, cache, job runs, outgoing calls, requests, database queries, scheduled tasks, queue sizes, queue workers and Octane workers")
	scale := flag.Float64("telemetry-scale", 1, "multiply the telemetry volume")
	jobsOnly := flag.Bool("jobs-only", false, "seed only queue job runs: no events and no other telemetry")
	requestsOnly := flag.Bool("requests-only", false, "seed only requests: no events and no other telemetry")
	longOnly := flag.Bool("long-tables-only", false, "seed only the Shop API's back office, whose many names give every table more than one page: no events and no other telemetry")
	queriesOnly := flag.Bool("queries-only", false, "seed only database queries: no events and no other telemetry")
	breakdownsOnly := flag.Bool("breakdowns-only", false, "seed only example requests, queries and calls, and the job runs that say where their time went: no events and no totals")
	scheduleOnly := flag.Bool("schedule-only", false, "seed only scheduled tasks: no events and no other telemetry")
	octaneOnly := flag.Bool("octane-only", false, "seed only Octane workers: no events and no other telemetry")
	queuesOnly := flag.Bool("queues-only", false, "seed only queue sizes: no events and no other telemetry")
	workersOnly := flag.Bool("workers-only", false, "seed only queue workers: no events and no other telemetry")
	redisOnly := flag.Bool("redis-only", false, "seed only demo Redis servers. A running Faultbox can't reach them, so they show as failing from its next check on")
	postgresOnly := flag.Bool("postgres-only", false, "seed only demo PostgreSQL servers, which show as failing from a running Faultbox's next check on, and the real one at FAULTBOX_SEED_POSTGRES_URL if that is set, encrypted with FAULTBOX_SECRET; both are read from .env when not set")
	typesenseOnly := flag.Bool("typesense-only", false, "seed only demo Typesense servers, which show as failing from a running Faultbox's next check on, and the real one at FAULTBOX_SEED_TYPESENSE_URL with the key FAULTBOX_SEED_TYPESENSE_KEY if those are set, encrypted with FAULTBOX_SECRET; all are read from .env when not set")
	live := flag.Bool("live", false, "afterwards, keep reporting the Octane workers, queue sizes and queue workers every minute until Ctrl+C")
	flag.Parse()

	o := options{events: *total, days: *days, scale: *scale, telemetry: *telemetry, live: *live}
	o.octane = *telemetry && !*jobsOnly && !*requestsOnly && !*longOnly && !*queriesOnly && !*breakdownsOnly
	o.schedule, o.queues, o.workers = o.octane, o.octane, o.octane
	if *jobsOnly {
		o.events, o.telemetry, o.only = 0, true, onlyJobs
	}
	if *requestsOnly {
		o.events, o.telemetry, o.only = 0, true, onlyRequests
	}
	if *longOnly {
		o.events, o.telemetry, o.only, o.schedule = 0, true, onlyLong, true
	}
	if *queriesOnly {
		o.events, o.telemetry, o.only = 0, true, onlyQueries
	}
	if *breakdownsOnly {
		o.events, o.telemetry, o.only = 0, true, onlyBreakdowns
	}
	if *octaneOnly {
		o.events, o.telemetry, o.schedule, o.queues, o.workers, o.octane = 0, false, false, false, false, true
	}
	if *scheduleOnly {
		o.events, o.telemetry, o.schedule, o.queues, o.workers, o.octane = 0, false, true, false, false, false
	}
	if *queuesOnly {
		o.events, o.telemetry, o.schedule, o.queues, o.workers, o.octane = 0, false, false, true, false, false
	}
	if *workersOnly {
		o.events, o.telemetry, o.schedule, o.queues, o.workers, o.octane = 0, false, false, false, true, false
	}
	if *redisOnly {
		o.events, o.telemetry, o.schedule, o.queues, o.workers, o.octane, o.redis = 0, false, false, false, false, false, true
	}
	if *postgresOnly {
		o.events, o.telemetry, o.schedule, o.queues, o.workers, o.octane, o.postgres = 0, false, false, false, false, false, true
	}
	if *typesenseOnly {
		o.events, o.telemetry, o.schedule, o.queues, o.workers, o.octane, o.typesense = 0, false, false, false, false, false, true
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, *dbPath, *fixtures, o); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

// options is what to seed.
type options struct {
	events, days int
	scale        float64
	telemetry    bool
	only         string // onlyJobs, onlyRequests, onlyQueries, onlyBreakdowns or onlyLong; "" for all telemetry
	schedule     bool
	queues       bool
	workers      bool
	octane, live bool
	redis        bool
	postgres     bool
	typesense    bool
}

func run(ctx context.Context, dbPath, fixtureDir string, o options) error {
	total, days, scale := o.events, o.days, o.scale
	if days < 1 || total < 0 || scale <= 0 {
		return fmt.Errorf("-days and -telemetry-scale must be positive, -events zero or more")
	}
	st, err := store.Open(ctx, dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	keys, err := ensureProjects(ctx, st)
	if err != nil {
		return err
	}

	list := issues()
	var weights float64
	for _, is := range list {
		b, err := os.ReadFile(filepath.Join(fixtureDir, is.fixture+".json")) //nolint:gosec // G304: dev tool reading the fixture directory it was given
		if err != nil {
			return fmt.Errorf("read fixture (run from the repo root or pass -fixtures): %w", err)
		}
		if err := json.Unmarshal(b, &is.tmpl); err != nil {
			return fmt.Errorf("parse fixture %s: %w", is.fixture, err)
		}
		if is.edit != nil {
			is.edit(is.tmpl)
		}
		if is.kind == "" {
			is.kind = ingest.KindException
		}
		weights += is.weight
	}

	// Demo-data shape only; nothing here needs to be unpredictable.
	rng := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 7)) //nolint:gosec // G404: see above

	// Each issue's first event carries a known marker ID, so the result hook
	// can learn the issue's ID. The map is complete before the processor
	// starts and only read afterwards, so the collector goroutine can use it
	// without locking.
	byUUID := make(map[string]*issue, len(list))
	markers := make([]string, len(list))
	for i, is := range list {
		markers[i] = newUUID()
		byUUID[markers[i]] = is
	}

	// The real pipeline. A bounded queue keeps memory flat however many
	// events are seeded; when it fills up we wait for the processor to drain it.
	results := make(chan []store.IngestResult, 64)
	q := ingest.NewQueue(5000, 256<<20)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	metrics := &ingest.Metrics{}
	proc := ingest.NewProcessor(q, st, metrics, logger, ingest.ProcessorOptions{
		BatchSize: 500,
		OnResults: func(r []store.IngestResult) { results <- r },
	})
	proc.Start()
	collected := make(chan struct{})
	go func() {
		for batch := range results {
			for _, r := range batch {
				if is := byUUID[r.UUID]; is != nil && r.IssueID != 0 {
					is.id = r.IssueID
				}
			}
		}
		close(collected)
	}()

	now := time.Now().UTC()
	period := time.Duration(days) * 24 * time.Hour
	rejected := 0
	var failures []failure
	started := time.Now()
	lastReport := started
	for i, is := range list {
		if total == 0 {
			break
		}
		n := max(1, int(math.Round(float64(total)*is.weight/weights)))
		p := projects[is.project]
		for j := range n {
			at := now.Add(-pickAge(rng, is.shape, period))
			m := clone(is.tmpl)
			id := newUUID()
			if j == 0 {
				id = markers[i]
			}
			m["event_id"] = id
			m["timestamp"] = at.Format(time.RFC3339Nano)
			m["release"] = releaseAt(at, now, period)
			if len(p.envs) > 0 {
				m["environment"] = p.envs[0]
				if len(p.envs) > 1 && rng.IntN(5) == 0 {
					m["environment"] = p.envs[1]
				}
			} else if rng.IntN(6) == 0 {
				m["environment"] = "staging"
			} else {
				m["environment"] = "production"
			}
			if job, ok := m["job"].(payload); ok {
				job["id"] = newUUID()
				// Some runs are retries that failed and will run again.
				if rng.IntN(5) < 2 {
					tries := 3
					if mt, ok := job["max_tries"].(float64); ok && mt > 1 {
						tries = int(mt)
					}
					job["kind"] = "attempt"
					job["attempts"] = 1 + rng.IntN(tries-1)
				}
			}

			if is.route != "" {
				m["correlation_id"] = newUUID()
			}
			if f, ok := failureOf(is, m, at); ok {
				failures = append(failures, f)
			}
			body, _ := json.Marshal(m)
			pl, err := ingest.Decode(bytes.NewReader(body))
			if err == nil {
				var ev *ingest.Event
				// Validate against a clock just after the event, so old timestamps pass.
				ev, err = ingest.Validate(pl, is.kind, p.id, p.envs, at.Add(time.Minute), len(body))
				if err == nil {
					err = enqueue(ctx, q, proc, ev)
				}
			}
			if err == nil {
				if time.Since(lastReport) > 5*time.Second {
					lastReport = time.Now()
					rate := float64(metrics.Processed.Load()) / time.Since(started).Seconds()
					fmt.Fprintf(os.Stderr, "  %d / %d events stored (%.0f/s)\n", metrics.Processed.Load(), total, rate)
				}
			} else {
				rejected++
				if rejected <= 3 {
					fmt.Fprintf(os.Stderr, "skipped an event of %s: %v\n", is.fixture, err)
				}
			}
		}
	}

	if err := proc.Flush(ctx); err != nil {
		return err
	}
	shutdownCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := proc.Shutdown(shutdownCtx); err != nil {
		return err
	}
	close(results)
	<-collected

	for _, is := range list {
		if is.status != "" && is.id != 0 {
			if err := st.SetIssueStatus(ctx, is.id, is.status); err != nil {
				return err
			}
		}
	}

	fmt.Printf("Seeded %d events into %d issues across %d projects (%d days) in %s\n",
		metrics.Processed.Load(), len(list), len(projects), days, dbPath)
	if o.telemetry {
		batches, items, err := seedTelemetry(ctx, st, rng, days, scale, o.only, failures)
		if err != nil {
			return fmt.Errorf("seed telemetry: %w", err)
		}
		fmt.Printf("Seeded %d telemetry batches (%d notifications, mails, command runs, cache, outgoing and request totals, and job runs)\n", batches, items)
	}
	if o.schedule {
		runs, err := seedSchedule(ctx, st, rng, days, adminSchedule(), o.only == onlyLong)
		if err != nil {
			return fmt.Errorf("seed scheduled tasks: %w", err)
		}
		fmt.Printf("Seeded %d scheduled task runs\n", runs)
	}
	var sim *octaneSim
	if o.octane {
		var reports int
		if sim, reports, err = seedOctane(ctx, st, rng, days); err != nil {
			return fmt.Errorf("seed Octane workers: %w", err)
		}
		fmt.Printf("Seeded %d Octane reports for %s\n", reports, projects[octaneProject].name)
	}
	var queues *queueSim
	if o.queues {
		var reports int
		if queues, reports, err = seedQueueSizes(ctx, st, rng, days); err != nil {
			return fmt.Errorf("seed queue sizes: %w", err)
		}
		fmt.Printf("Seeded %d queue size reports\n", reports)
	}
	var workers *workerSim
	if o.workers {
		var reports int
		if workers, reports, err = seedWorkers(ctx, st, rng); err != nil {
			return fmt.Errorf("seed queue workers: %w", err)
		}
		fmt.Printf("Seeded %d queue workers\n", reports)
	}
	if o.redis {
		servers, checks, err := seedRedis(ctx, st, rng, time.Now(), days)
		if err != nil {
			return fmt.Errorf("seed Redis servers: %w", err)
		}
		fmt.Printf("Seeded %d checks of %d Redis servers\n", checks, servers)
	}
	if o.postgres {
		servers, checks, err := seedPostgresDemo(ctx, st, rng, setting("FAULTBOX_SECRET", ".env"), time.Now(), days)
		if err != nil {
			return fmt.Errorf("seed PostgreSQL servers: %w", err)
		}
		fmt.Printf("Seeded %d checks of %d demo PostgreSQL servers\n", checks, servers)
		if endpoint := setting("FAULTBOX_SEED_POSTGRES_URL", ".env"); endpoint != "" {
			if err := seedPostgres(ctx, st, setting("FAULTBOX_SECRET", ".env"), endpoint); err != nil {
				return fmt.Errorf("save PostgreSQL server: %w", err)
			}
			fmt.Printf("Checked and saved the PostgreSQL server %q, with its URL encrypted\n", postgresName)
		} else {
			fmt.Println("FAULTBOX_SEED_POSTGRES_URL is not set, so no real PostgreSQL server was added (see .env.example)")
		}
	}
	if o.typesense {
		servers, checks, err := seedTypesenseDemo(ctx, st, rng, setting("FAULTBOX_SECRET", ".env"), time.Now(), days)
		if err != nil {
			return fmt.Errorf("seed Typesense servers: %w", err)
		}
		fmt.Printf("Seeded %d checks of %d demo Typesense servers\n", checks, servers)
		if address := setting("FAULTBOX_SEED_TYPESENSE_URL", ".env"); address != "" {
			if err := seedTypesense(ctx, st, setting("FAULTBOX_SECRET", ".env"), address, setting("FAULTBOX_SEED_TYPESENSE_KEY", ".env")); err != nil {
				return fmt.Errorf("save Typesense server: %w", err)
			}
			fmt.Printf("Checked and saved the Typesense server %q, with its login encrypted\n", typesenseName)
		} else {
			fmt.Println("FAULTBOX_SEED_TYPESENSE_URL is not set, so no real Typesense server was added (see .env.example)")
		}
	}
	if f := metrics.Failed.Load(); f > 0 || rejected > 0 {
		fmt.Printf("  %d failed to store, %d rejected by validation\n", f, rejected)
	}
	for _, p := range projects {
		if k := keys[p.name]; k != "" {
			fmt.Printf("  New project %-15s API key %s\n", p.name, k)
		}
	}
	if o.live && (sim != nil || queues != nil || workers != nil) {
		return live(ctx, st, sim, queues, workers)
	}
	return nil
}

// enqueue adds an event, waiting for the processor to drain the queue
// whenever it is full.
func enqueue(ctx context.Context, q *ingest.Queue, proc *ingest.Processor, ev *ingest.Event) error {
	for {
		err := q.Enqueue(ev)
		if !errors.Is(err, ingest.ErrQueueFull) {
			return err
		}
		if err := proc.Flush(ctx); err != nil {
			return err
		}
	}
}

// ensureProjects finds or creates the demo projects. It returns the API key
// of each project it created; existing projects keep their keys.
func ensureProjects(ctx context.Context, st *store.Store) (map[string]string, error) {
	existing, err := st.Projects(ctx)
	if err != nil {
		return nil, err
	}
	keys := map[string]string{}
	for _, p := range projects {
		p.id = 0 // in tests, another database had them
		for _, e := range existing {
			if strings.EqualFold(e.Name, p.name) {
				p.id = e.ID
				p.envs = e.Environments
			}
		}
		if p.id != 0 {
			continue
		}
		key, hash, hint, err := auth.NewAPIKey()
		if err != nil {
			return nil, err
		}
		created, err := st.CreateProject(ctx, p.name, p.envs, hash, hint)
		if err != nil {
			return nil, fmt.Errorf("create project %s: %w", p.name, err)
		}
		p.id = created.ID
		keys[p.name] = key
	}
	return keys, nil
}

// pickAge returns how long ago an event happened, following the issue's shape.
func pickAge(rng *rand.Rand, s shape, period time.Duration) time.Duration {
	f := rng.Float64()
	switch s {
	case growing:
		f = 1 - math.Sqrt(rng.Float64()) // denser near now
	case spike:
		center := 0.15 + 0.1*rng.NormFloat64()*0.3
		f = math.Min(math.Max(center+rng.NormFloat64()*0.03, 0.08), 0.35)
	case newToday:
		return time.Duration(rng.Float64() * float64(20*time.Hour))
	case stopped:
		f = 0.5 + rng.Float64()*0.5
	}
	return time.Duration(f * float64(period))
}

// releaseAt picks the release that was live at the event's time.
func releaseAt(at, now time.Time, period time.Duration) string {
	age := float64(now.Sub(at)) / float64(period) // 0 = now, 1 = start
	i := len(releases) - 1 - int(age*float64(len(releases)))
	return releases[max(0, min(len(releases)-1, i))]
}

func setException(m payload, typ, msg, class, fn, file string, line int) {
	ex := m["exception"].(payload)
	ex["type"] = typ
	ex["message"] = msg
	frames, _ := ex["frames"].([]any)
	top := payload{"file": "/var/www/html/" + file, "line": line, "function": fn, "class": class}
	// Keep the framework frames below so traces look real.
	var rest []any
	for _, f := range frames {
		if fm, ok := f.(payload); ok && strings.Contains(fmt.Sprint(fm["file"]), "/vendor/") {
			rest = append(rest, f)
		}
	}
	ex["frames"] = append([]any{top}, rest...)
}

func setRequest(m payload, method, url, route string, status int) {
	req, ok := m["request"].(payload)
	if !ok {
		req = payload{}
		m["request"] = req
	}
	req["method"] = method
	req["url"] = url
	req["status_code"] = status
	if route != "" {
		req["route"] = route
	} else {
		delete(req, "route")
	}
}

func setJob(m payload, name, queue string) {
	if job, ok := m["job"].(payload); ok {
		job["name"] = name
		job["queue"] = queue
	}
}

func clone(m payload) payload {
	b, _ := json.Marshal(m)
	var out payload
	_ = json.Unmarshal(b, &out)
	return out
}

func newUUID() string {
	var b [16]byte
	_, _ = crand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
