package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/redismon"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Redis demo data: servers in every state of the page. They don't exist, so a
// running server can't check them: the monitored ones fail from its next
// check on, and keep their history. That is why they are only seeded on
// request (-redis-only).

const mib = 1 << 20

type redisSpec struct {
	name    string
	limit   int64 // maxmemory; 0 for none
	alerts  bool
	clients float64
	keyKiB  float64 // memory per key
	paused  time.Duration
	failing string // the last check's error; it has failed for two hours
	restart time.Duration
	// memory is what it uses; load is the time of day's, 0 to 1.
	memory func(ago time.Duration, load float64) float64
}

func days(d time.Duration) float64 { return d.Hours() / 24 }

var redisSpecs = []redisSpec{
	{name: "Shop cache", limit: 512 * mib, alerts: true, clients: 64, keyKiB: 4, restart: 60 * 24 * time.Hour,
		// Filling up: past 80% since this week.
		memory: func(ago time.Duration, load float64) float64 { return (440 - 9*days(ago) + 24*load) * mib }},
	{name: "Queues", limit: 256 * mib, alerts: true, clients: 38, keyKiB: 1.5, restart: 75 * time.Hour,
		// Jobs piled up for a few hours, three days ago, until a restart.
		memory: func(ago time.Duration, load float64) float64 {
			pile := 0.0
			if h := ago.Hours(); h > 75 && h < 82 {
				pile = 190 * (82 - h) / 7
			}
			return (22 + 18*load + pile) * mib
		}},
	{name: "Sessions", clients: 21, keyKiB: 0.8, restart: 19 * 24 * time.Hour,
		memory: func(_ time.Duration, load float64) float64 { return (70 + 55*load) * mib }},
	{name: "Search cache", limit: 1024 * mib, clients: 12, keyKiB: 9, restart: 33 * 24 * time.Hour,
		failing: "Redis refused the connection; check the host and port.",
		memory:  func(_ time.Duration, load float64) float64 { return (380 + 60*load) * mib }},
	{name: "Old staging", limit: 128 * mib, clients: 2, keyKiB: 2, restart: 90 * 24 * time.Hour, paused: 5 * 24 * time.Hour,
		memory: func(time.Duration, float64) float64 { return 31 * mib }},
}

// seedRedis stores a check every five minutes for the `period` days up to now. A
// server that is already there is left alone.
func seedRedis(ctx context.Context, st *store.Store, rng *rand.Rand, now time.Time, period int) (servers, checks int, err error) {
	defer st.SetClock(time.Now)
	now = now.UTC()
	for _, spec := range redisSpecs {
		id, err := st.SaveRedisTarget(ctx, store.RedisTarget{
			Name: spec.name, Endpoint: []byte("demo"), Enabled: spec.paused == 0, AlertEnabled: spec.alerts,
		})
		if errors.Is(err, store.ErrConflict) {
			continue
		}
		if err != nil {
			return servers, checks, fmt.Errorf("save %s: %w", spec.name, err)
		}
		servers++
		until := now.Add(-spec.paused)
		if spec.failing != "" {
			until = now.Add(-2 * time.Hour)
		}
		for at := until.Add(-time.Duration(period)*24*time.Hour + spec.paused); !at.After(until); at = at.Add(redismon.Interval) {
			ago := now.Sub(at)
			load := (1 - math.Cos(2*math.Pi*(float64(at.Hour())+float64(at.Minute())/60-3)/24)) / 2
			used := int64(spec.memory(ago, load) * (0.985 + 0.03*rng.Float64()))
			up := spec.restart - ago
			if up < 0 { // before the last restart
				up += 40 * 24 * time.Hour
			}
			st.SetClock(func() time.Time { return at })
			if err := st.RecordRedisCheck(ctx, store.RedisSample{
				TargetID: id, SampledAt: at, UsedMemory: used, MaxMemory: spec.limit,
				ConnectedClients: max(1, int64(spec.clients*(0.35+0.65*load)*(0.9+0.2*rng.Float64()))), // the check itself is one
				KeyCount:         int64(float64(used) / 1024 / spec.keyKiB), UptimeSeconds: int64(up.Seconds()),
			}, ""); err != nil {
				return servers, checks, fmt.Errorf("store a check of %s: %w", spec.name, err)
			}
			checks++
		}
		if spec.failing != "" {
			st.SetClock(func() time.Time { return now })
			if err := st.RecordRedisCheck(ctx, store.RedisSample{TargetID: id}, spec.failing); err != nil {
				return servers, checks, err
			}
		}
	}
	return servers, checks, nil
}
