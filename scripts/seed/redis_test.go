package main

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// The demo servers show every state of the Redis page, and seeding them again
// neither fails nor doubles their history. Their load follows the time of day,
// so it is seeded at the quietest hour and the busiest.
func TestSeededRedisFillsThePage(t *testing.T) {
	midnight := time.Now().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	t.Run("night", func(t *testing.T) { testSeededRedis(t, midnight.Add(3*time.Hour)) })
	t.Run("day", func(t *testing.T) { testSeededRedis(t, midnight.Add(15*time.Hour)) })
}

func testSeededRedis(t *testing.T, now time.Time) {
	t.Helper()
	ctx := t.Context()
	st := testutil.OpenStore(t)
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: deterministic demo data, not security
	servers, checks, err := seedRedis(ctx, st, rng, now, 7)
	if err != nil || servers != len(redisSpecs) || checks < 4*7*280 {
		t.Fatalf("%d servers, %d checks, %v", servers, checks, err)
	}
	statuses, err := st.RedisStatuses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, s := range statuses {
		if s.Latest == nil {
			t.Fatalf("%s has no figures", s.Target.Name)
		}
		if s.Latest.UptimeSeconds <= 0 || s.Latest.KeyCount <= 0 || s.Latest.ConnectedClients <= 0 {
			t.Errorf("%s: %+v", s.Target.Name, *s.Latest)
		}
		seen["failing"] = seen["failing"] || s.Target.LastError != ""
		seen["paused"] = seen["paused"] || !s.Target.Enabled
		seen["no limit"] = seen["no limit"] || s.Latest.MaxMemory == 0
		seen["over 80%"] = seen["over 80%"] || s.Latest.Percent() >= 80
	}
	for _, state := range []string{"failing", "paused", "no limit", "over 80%"} {
		if !seen[state] {
			t.Errorf("no server is %s", state)
		}
	}
	trends, err := st.RedisTrends(ctx, store.RedisWindow{Step: 24 * time.Hour, Steps: 7}, 0)
	if err != nil || len(trends) != len(redisSpecs) {
		t.Fatalf("%d trends, %v", len(trends), err)
	}
	if servers, checks, err := seedRedis(ctx, st, rng, now, 7); err != nil || servers != 0 || checks != 0 {
		t.Errorf("seeding again: %d servers, %d checks, %v", servers, checks, err)
	}
}
