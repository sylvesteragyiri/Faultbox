package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/pgmon"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// postgresName is what the server at FAULTBOX_SEED_POSTGRES_URL is called.
const postgresName = "Development PostgreSQL"

// seedPostgres checks the PostgreSQL server at endpoint and saves it, sealed
// with the key the server derives from secret. Like the form, it refuses a
// user that can do more than monitor. Doing it again replaces the saved URL,
// for example after a new password. Errors never contain the URL: it holds a
// password.
func seedPostgres(ctx context.Context, st *store.Store, secret, endpoint string) error {
	if len(secret) < 32 {
		return errors.New("FAULTBOX_SECRET must be set to the server's secret (at least 32 bytes), or Faultbox couldn't read the URL")
	}
	reading, err := pgmon.Inspect(ctx, endpoint, pgmon.Want{Sizes: true, Tables: true})
	if err != nil {
		return fmt.Errorf("FAULTBOX_SEED_POSTGRES_URL: %w", err)
	}
	sealed, err := sealURL(secret, endpoint)
	if err != nil {
		return err
	}
	statuses, err := st.PostgresStatuses(ctx)
	if err != nil {
		return err
	}
	target := newPostgresTarget(postgresName)
	for _, s := range statuses {
		if s.Target.Name == postgresName {
			target = s.Target
		}
	}
	target.Endpoint = sealed
	id, err := st.SavePostgresTarget(ctx, target)
	if err != nil {
		return err
	}
	reading.State.At = time.Now().UTC()
	return st.RecordPostgresCheck(ctx, store.PostgresCheck{TargetID: id, State: reading.State, Sizes: reading.Sizes})
}

func sealURL(secret, endpoint string) ([]byte, error) {
	keys, err := auth.DeriveKeys([]byte(secret))
	if err != nil {
		return nil, fmt.Errorf("derive the encryption key: %w", err)
	}
	sealed, err := auth.Seal(keys.Encryption, []byte(endpoint))
	if err != nil {
		return nil, fmt.Errorf("encrypt the URL: %w", err)
	}
	return sealed, nil
}

func newPostgresTarget(name string) store.PostgresTarget {
	return store.PostgresTarget{Name: name, Enabled: true, StuckMinutes: store.DefaultPostgresStuckMinutes,
		BlockedMinutes: store.DefaultPostgresBlockedMinutes, IgnoreApps: store.DefaultPostgresIgnoreApps}
}

// Demo servers in every state of the pages. Like the demo Redis servers they
// don't exist, so a running Faultbox shows them as failing from its next check
// on, with their history. Their alerts are off, or it would send one for each.
type postgresSpec struct {
	name             string
	limit            int64
	version          string
	replica          bool
	connections      float64 // at the busiest time of day
	perMinute        float64 // transactions, likewise
	hits             float64 // cache hit rate
	gib, growthMiB   float64 // size, and how much it grows a day
	paused           time.Duration
	failing, blocked bool
}

var postgresSpecs = []postgresSpec{
	{name: "Shop database", limit: 200, version: "18.7", connections: 74, perMinute: 5200, hits: 0.994, gib: 38, growthMiB: 210},
	{name: "Billing", limit: 100, version: "17.12", connections: 96, perMinute: 1900, hits: 0.987, gib: 12, growthMiB: 60},
	{name: "Warehouse", limit: 100, version: "16.16", connections: 31, perMinute: 420, hits: 0.91, gib: 140, growthMiB: 900, blocked: true},
	{name: "Shop replica", limit: 200, version: "18.7", replica: true, connections: 22, perMinute: 2600, hits: 0.99, gib: 38, growthMiB: 210, failing: true},
	{name: "Old CRM", limit: 50, version: "15.20", connections: 6, perMinute: 15, hits: 0.998, gib: 2, paused: 5 * 24 * time.Hour},
}

// seedPostgresDemo stores a check for every 5-minute step of the `period` days
// up to now. A server that is already there is left alone.
func seedPostgresDemo(ctx context.Context, st *store.Store, rng *rand.Rand, secret string, now time.Time, period int) (servers, checks int, err error) {
	now = now.UTC()
	endpoint := []byte("demo") // can't be decrypted, which a running Faultbox reports as well
	if len(secret) >= 32 {
		// No host name can end in .invalid.
		if endpoint, err = sealURL(secret, "postgres://demo:demo@postgres.demo.invalid/postgres"); err != nil {
			return 0, 0, err
		}
	}
	for _, spec := range postgresSpecs {
		target := newPostgresTarget(spec.name)
		target.Endpoint, target.Enabled = endpoint, spec.paused == 0
		id, err := st.SavePostgresTarget(ctx, target)
		if errors.Is(err, store.ErrConflict) {
			continue
		}
		if err != nil {
			return servers, checks, fmt.Errorf("save %s: %w", spec.name, err)
		}
		servers++
		until := now.Add(-spec.paused)
		if spec.failing {
			until = now.Add(-2 * time.Hour)
		}
		for at := now.AddDate(0, 0, -period); !at.After(until); at = at.Add(store.PostgresPeriod) {
			if err := st.RecordPostgresCheck(ctx, spec.check(id, at, now, until, rng)); err != nil {
				return servers, checks, fmt.Errorf("store a check of %s: %w", spec.name, err)
			}
			checks++
		}
		if spec.failing {
			if _, err := st.RecordPostgresFailure(ctx, id, now, "PostgreSQL did not respond in time."); err != nil {
				return servers, checks, err
			}
		}
	}
	return servers, checks, nil
}

func (spec postgresSpec) check(id int64, at, now, until time.Time, rng *rand.Rand) store.PostgresCheck {
	ago := now.Sub(at)
	last := at.Add(store.PostgresPeriod).After(until)
	load := (1 - math.Cos(2*math.Pi*(float64(at.Hour())+float64(at.Minute())/60-3)/24)) / 2
	jitter := func() float64 { return 0.9 + 0.2*rng.Float64() }
	used := max(4, int64(spec.connections*(0.35+0.65*load)*jitter()))
	if last && spec.connections > 0.9*float64(spec.limit) {
		used = spec.limit * 92 / 100 // nearly full, whatever the time of day
	}
	used = min(used, spec.limit)
	state := store.PostgresState{
		At: at, Version: spec.version, StartedAt: now.AddDate(0, 0, -60), Replica: spec.replica, MaxConnections: spec.limit,
		Connections: used, Active: 1 + int64(float64(used)*0.12*jitter()), IdleInTransaction: rng.Int64N(3),
		LongestQueryMs: 20 + rng.Int64N(1800), Clients: []store.PostgresClient{
			{User: "app", Application: "horizon", Database: "app", Connections: used / 2}, {User: "app", Application: "octane", Database: "app", Connections: used / 4},
			{User: "reports", Application: "Metabase", Database: "reports", Connections: used / 8},
		},
	}
	state.Idle = max(0, used-state.Active-state.IdleInTransaction)
	state.LongestTxMs = state.LongestQueryMs + rng.Int64N(400)
	minutes := store.PostgresPeriod.Minutes()
	n := store.PostgresCounts{CoveredMs: store.PostgresPeriod.Milliseconds(), Commits: int64(spec.perMinute * minutes * (0.15 + 0.85*load) * jitter())}
	n.Rollbacks = n.Commits / 260
	blocks := float64(n.Commits) * 40
	hits := min(0.9995, spec.hits+0.004*(rng.Float64()-0.5))
	n.BlocksHit, n.BlocksRead = int64(blocks*hits), int64(blocks*(1-hits))
	if at.Hour() == 2 { // the nightly report
		n.TempBytes, state.LongestTxMs, state.LongestQueryMs = int64(180*jitter())<<20, 190_000, 184_000
	}
	if rng.IntN(1500) == 0 {
		n.Deadlocks = 1
	}
	if spec.blocked && (last || rng.IntN(400) == 0) {
		state.Blocked, state.LongestBlockedMs, state.LongestTxMs, state.IdleInTransaction = 2, 92_000, 412_000, 1
		state.Sessions = []store.PostgresSession{
			{PID: 41822, Database: "warehouse", User: "app", Application: "horizon", State: "active", Waiting: true, QueryMs: 92_000, TransactionMs: 92_400, WaitingMs: 92_000,
				BlockedBy: []int64{41377}, Query: "UPDATE stock_levels SET reserved = reserved + ? WHERE sku = ? AND warehouse_id = ?"},
			{PID: 41830, Database: "warehouse", User: "app", Application: "octane", State: "active", Waiting: true, QueryMs: 31_000, TransactionMs: 31_100, WaitingMs: 31_000,
				BlockedBy: []int64{41822}, Query: "SELECT * FROM stock_levels WHERE sku = ? FOR UPDATE"},
			{PID: 41377, Database: "warehouse", User: "admin", Application: "TablePlus", State: "idle in transaction", TransactionMs: 412_000,
				Query: "UPDATE stock_levels SET counted_at = now()"},
		}
	}
	check := store.PostgresCheck{TargetID: id, State: state, Counts: n}
	if last || at.Sub(at.Truncate(6*time.Hour)) < store.PostgresPeriod {
		total := (spec.gib*1024 - spec.growthMiB*days(ago)) * mib
		for _, part := range []struct {
			name  string
			share float64
		}{{"app", 0.82}, {"reports", 0.17}, {"postgres", 0.01}} {
			check.Sizes = append(check.Sizes, store.PostgresSize{Database: part.name, Bytes: int64(total * part.share)})
			check.State.SizeBytes += int64(total * part.share)
		}
	}
	return check
}

// setting reads a setting from the environment or else from an env file, as
// scripts/dev.ps1 does. It is "" when neither has it.
func setting(name, envFile string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	b, err := os.ReadFile(envFile) //nolint:gosec // G304: dev tool reading its own settings
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(b)) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok && strings.TrimSpace(key) == name {
			return strings.Trim(strings.TrimSpace(value), `"'`)
		}
	}
	return ""
}
