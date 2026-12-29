package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/internal/tsmon"
)

// typesenseName is what the server at FAULTBOX_SEED_TYPESENSE_URL is called.
const typesenseName = "Development Typesense"

// seedTypesense checks the Typesense server at address and saves it, sealed
// with the key the server derives from secret. Like the form, it refuses an
// API key that can do more than monitor. Doing it again replaces the login.
// Errors never contain the key.
func seedTypesense(ctx context.Context, st *store.Store, secret, address, apiKey string) error {
	if len(secret) < 32 {
		return errors.New("FAULTBOX_SECRET must be set to the server's secret (at least 32 bytes), or Faultbox couldn't read the login")
	}
	login, err := tsmon.NewLogin(address, apiKey)
	if err != nil {
		return fmt.Errorf("FAULTBOX_SEED_TYPESENSE_URL and FAULTBOX_SEED_TYPESENSE_KEY: %w", err)
	}
	state, err := tsmon.Verify(ctx, login)
	if err != nil {
		var refused *tsmon.RightsError
		if errors.As(err, &refused) {
			return fmt.Errorf("%w %v", err, refused.Findings)
		}
		return err
	}
	statuses, err := st.TypesenseStatuses(ctx)
	if err != nil {
		return err
	}
	target := store.TypesenseTarget{Name: typesenseName, Enabled: true}
	for _, s := range statuses {
		if s.Target.Name == typesenseName {
			target = s.Target
		}
	}
	if target.Endpoint, err = sealTypesense(secret, login); err != nil {
		return err
	}
	id, err := st.SaveTypesenseTarget(ctx, target)
	if err != nil {
		return err
	}
	state.At = time.Now().UTC()
	_, err = st.RecordTypesenseCheck(ctx, id, state)
	return err
}

func sealTypesense(secret string, login tsmon.Login) ([]byte, error) {
	keys, err := auth.DeriveKeys([]byte(secret))
	if err != nil {
		return nil, fmt.Errorf("derive the encryption key: %w", err)
	}
	return login.Seal(keys.Encryption)
}

// Demo servers in every state of the pages. Like the demo PostgreSQL servers
// they don't exist, so a running Faultbox shows them as failing from its next
// check on, with their history. Their alerts are off.
type typesenseSpec struct {
	name, version, role string
	problem             string  // of the last day
	memory, process     float64 // GiB in use on the machine and by Typesense, now
	memoryTotal, limit  int64   // GiB
	growth              float64 // GiB of memory a day
	disk                float64 // GiB in use, now
	diskTotal           int64   // GiB
	perSecond, millis   float64 // searches at the busiest time of day, and how long one takes
	paused              time.Duration
	failing             bool
}

var typesenseSpecs = []typesenseSpec{
	{name: "Product search", version: "30.2", role: store.TypesenseLeader, memory: 9.1, process: 6.8, memoryTotal: 16, growth: 0.05, disk: 48, diskTotal: 160, perSecond: 64, millis: 4},
	{name: "Catalogue", version: "30.2", role: store.TypesenseLeader, memory: 29.8, process: 27.4, memoryTotal: 32, growth: 0.35, disk: 71, diskTotal: 200, perSecond: 22, millis: 38},
	{name: "Help centre", version: "29.0", role: store.TypesenseLeader, problem: store.TypesenseOutOfDisk, memory: 3.2, process: 1.1, memoryTotal: 8, limit: 2, growth: 0.01, disk: 39.6, diskTotal: 40, perSecond: 3, millis: 2},
	{name: "Product search replica", version: "30.2", role: store.TypesenseFollower, memory: 8.7, process: 6.7, memoryTotal: 16, growth: 0.05, disk: 47, diskTotal: 160, perSecond: 41, millis: 5, failing: true},
	{name: "Old blog search", version: "27.1", role: store.TypesenseLeader, memory: 1.9, process: 0.4, memoryTotal: 4, disk: 9, diskTotal: 40, perSecond: 0.4, millis: 1, paused: 6 * 24 * time.Hour},
}

// seedTypesenseDemo stores a check for every 5-minute step of the `period`
// days up to now. A server that is already there is left alone.
func seedTypesenseDemo(ctx context.Context, st *store.Store, rng *rand.Rand, secret string, now time.Time, period int) (servers, checks int, err error) {
	now = now.UTC()
	endpoint := []byte("demo") // can't be decrypted, which a running Faultbox reports as well
	if len(secret) >= 32 {
		// No host name can end in .invalid.
		if endpoint, err = sealTypesense(secret, tsmon.Login{URL: "http://typesense.demo.invalid:8108", Key: "demo"}); err != nil {
			return 0, 0, err
		}
	}
	for _, spec := range typesenseSpecs {
		id, err := st.SaveTypesenseTarget(ctx, store.TypesenseTarget{Name: spec.name, Endpoint: endpoint, Enabled: spec.paused == 0, MemoryLimit: spec.limit << 30, SlowSearchMs: 100})
		if errors.Is(err, store.ErrConflict) {
			continue
		}
		if err != nil {
			return servers, checks, fmt.Errorf("save %s: %w", spec.name, err)
		}
		servers++
		until := now.Add(-spec.paused)
		if spec.failing {
			until = now.Add(-3 * time.Hour)
		}
		for at := now.AddDate(0, 0, -period); !at.After(until); at = at.Add(store.TypesensePeriod) {
			if _, err := st.RecordTypesenseCheck(ctx, id, spec.check(at, now, rng)); err != nil {
				return servers, checks, fmt.Errorf("store a check of %s: %w", spec.name, err)
			}
			checks++
		}
		if spec.failing {
			if _, err := st.RecordTypesenseFailure(ctx, id, now, "Typesense did not respond in time."); err != nil {
				return servers, checks, err
			}
		}
	}
	return servers, checks, nil
}

func (spec typesenseSpec) check(at, now time.Time, rng *rand.Rand) store.TypesenseState {
	ago := days(now.Sub(at))
	load := (1 - math.Cos(2*math.Pi*(float64(at.Hour())+float64(at.Minute())/60-3)/24)) / 2
	jitter := func() float64 { return 0.9 + 0.2*rng.Float64() }
	gib := func(n float64) int64 { return int64(n * (1 << 30)) }
	s := store.TypesenseState{
		At: at, Version: spec.version, Role: spec.role, MemoryTotal: spec.memoryTotal << 30, DiskTotal: spec.diskTotal << 30,
		MemoryUsed: gib(spec.memory - spec.growth*ago - 0.01*rng.Float64()), ProcessMemory: gib(max(0.2, spec.process-spec.growth*ago)),
		DiskUsed:   gib(max(1, spec.disk-0.3*ago)),
		CPUPercent: 3 + int64(35*load*jitter()),
		SearchRate: int64(10 * spec.perSecond * (0.1 + 0.9*load) * jitter()), SearchUs: int64(1000 * spec.millis * (0.7 + 0.5*load) * jitter()),
		WriteRate: rng.Int64N(25), WriteUs: 1500 + rng.Int64N(4000),
	}
	if at.Hour() == 4 { // the nightly import of the whole catalogue
		s.WriteRate, s.WriteUs, s.QueuedWrites = int64(120*jitter()), int64(45_000*jitter()), rng.Int64N(60)
		s.CPUPercent, s.SearchUs = int64(80*jitter()), s.SearchUs*2
	}
	if spec.problem != "" && ago < 1 {
		s.Problem, s.WriteRate, s.QueuedWrites = spec.problem, 0, 0
	}
	if s.SearchRate == 0 {
		s.SearchUs = -1
	}
	if s.WriteRate == 0 {
		s.WriteUs = -1
	}
	return s
}
