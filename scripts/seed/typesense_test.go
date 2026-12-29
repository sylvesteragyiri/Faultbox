package main

import (
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/internal/tsmon"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// The login is unreadable in the database, and readable with the key the
// server derives from FAULTBOX_SECRET. Seeding again replaces it.
func TestSeededTypesenseLoginIsEncrypted(t *testing.T) {
	ctx, st := t.Context(), testutil.OpenStore(t)
	keys, err := auth.DeriveKeys([]byte(postgresTestSecret))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		ts := testutil.NewFakeTypesense(t)
		if err := seedTypesense(ctx, st, postgresTestSecret, ts.URL, testutil.TypesenseKey); err != nil {
			t.Fatal(err)
		}
		list, err := st.TypesenseStatuses(ctx)
		if err != nil || len(list) != 1 || list[0].Target.Name != typesenseName || !list[0].Target.Enabled || list[0].State == nil || list[0].State.Version != "30.2" {
			t.Fatalf("servers = %+v, %v", list, err)
		}
		if strings.Contains(string(list[0].Target.Endpoint), "hunter2") {
			t.Fatal("the key is stored in the clear")
		}
		if login, err := tsmon.OpenLogin(keys.Encryption, list[0].Target.Endpoint); err != nil || login.URL != ts.URL || login.Key != testutil.TypesenseKey {
			t.Fatalf("opened login differs, %v", err)
		}
	}
}

func TestSeedTypesenseRefusesBadSettings(t *testing.T) {
	st, ts := testutil.OpenStore(t), testutil.NewFakeTypesense(t)
	for name, tc := range map[string]struct{ secret, address, key, want string }{
		"no secret":    {"", ts.URL, testutil.TypesenseKey, "FAULTBOX_SECRET"},
		"no key":       {postgresTestSecret, ts.URL, "", "FAULTBOX_SEED_TYPESENSE_KEY"},
		"other scheme": {postgresTestSecret, "redis://ts", testutil.TypesenseKey, "FAULTBOX_SEED_TYPESENSE_URL"},
		"wrong key":    {postgresTestSecret, ts.URL, "hunter2-wrong", "rejected"},
		"admin key":    {postgresTestSecret, ts.URL, testutil.TypesenseAdminKey, "more than monitor"},
	} {
		if err := seedTypesense(t.Context(), st, tc.secret, tc.address, tc.key); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if list, err := st.TypesenseStatuses(t.Context()); err != nil || len(list) != 0 {
		t.Fatalf("%d servers saved, %v", len(list), err)
	}
}

// The demo servers show every state of the pages at any time of day, and
// seeding them again neither fails nor doubles their history.
func TestSeededTypesenseFillsThePages(t *testing.T) {
	midnight := time.Now().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	for _, hour := range []int{3, 15} {
		t.Run(strconv.Itoa(hour), func(t *testing.T) {
			ctx, st, now := t.Context(), testutil.OpenStore(t), midnight.Add(time.Duration(hour)*time.Hour)
			rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: deterministic demo data, not security
			servers, checks, err := seedTypesenseDemo(ctx, st, rng, postgresTestSecret, now, 7)
			if err != nil || servers != len(typesenseSpecs) || checks < 4*7*280 {
				t.Fatalf("%d servers, %d checks, %v", servers, checks, err)
			}
			list, err := st.TypesenseStatuses(ctx)
			if err != nil {
				t.Fatal(err)
			}
			seen := map[string]bool{}
			for _, s := range list {
				if s.State == nil || s.Target.AlertEnabled || s.MemoryPercent() < 1 || s.MemoryPercent() > 100 || s.DiskPercent() < 1 || s.DiskPercent() > 100 {
					t.Fatalf("%s: %+v, memory %d%%, disk %d%%", s.Target.Name, s.State, s.MemoryPercent(), s.DiskPercent())
				}
				seen["failing"] = seen["failing"] || s.Target.LastError != ""
				seen["paused"] = seen["paused"] || !s.Target.Enabled
				seen["out of disk"] = seen["out of disk"] || s.State.Problem == store.TypesenseOutOfDisk
				seen["follower"] = seen["follower"] || s.State.Role == store.TypesenseFollower
				seen["over 90% memory"] = seen["over 90% memory"] || s.MemoryPercent() >= 90
			}
			for _, state := range []string{"failing", "paused", "out of disk", "follower", "over 90% memory"} {
				if !seen[state] {
					t.Errorf("no server is %s", state)
				}
			}
			if servers, checks, err := seedTypesenseDemo(ctx, st, rng, postgresTestSecret, now, 7); err != nil || servers != 0 || checks != 0 {
				t.Errorf("seeding again: %d servers, %d checks, %v", servers, checks, err)
			}
		})
	}
}
