package main

import (
	"bytes"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

const postgresTestSecret = "a-test-secret-of-at-least-32-bytes"

// The URL is stored as a Redis server's is: unreadable in the database, and
// readable with the key the server derives from FAULTBOX_SECRET. Seeding
// again replaces it.
func TestSeededPostgresURLIsEncrypted(t *testing.T) {
	ctx := t.Context()
	st := testutil.OpenStore(t)
	keys, err := auth.DeriveKeys([]byte(postgresTestSecret))
	if err != nil {
		t.Fatal(err)
	}
	db := testutil.NewFakePostgres(t)
	for _, endpoint := range []string{db.URL, strings.Replace(db.URL, "hunter2", "hunter3", 1)} {
		if err := seedPostgres(ctx, st, postgresTestSecret, endpoint); err != nil {
			t.Fatal(err)
		}
		targets, err := st.PostgresStatuses(ctx)
		if err != nil || len(targets) != 1 || targets[0].Target.Name != postgresName || !targets[0].Target.Enabled {
			t.Fatalf("targets = %d, %v", len(targets), err)
		}
		if targets[0].State == nil || targets[0].State.Connections != 12 {
			t.Fatalf("the check isn't stored: %+v", targets[0].State)
		}
		if bytes.Contains(targets[0].Target.Endpoint, []byte("hunter")) {
			t.Fatal("the password is stored in the clear")
		}
		if plain, err := auth.Unseal(keys.Encryption, targets[0].Target.Endpoint); err != nil || string(plain) != endpoint {
			t.Fatalf("unsealed URL differs, %v", err)
		}
	}
}

func TestSeedPostgresRefusesBadSettingsWithoutRepeatingThem(t *testing.T) {
	st := testutil.OpenStore(t)
	for name, tc := range map[string]struct{ secret, endpoint string }{
		"no secret":    {"", "postgres://faultbox:hunter2@db/postgres"},
		"short secret": {"short", "postgres://faultbox:hunter2@db/postgres"},
		"no URL":       {postgresTestSecret, ""},
		"other scheme": {postgresTestSecret, "redis://faultbox:hunter2@db/postgres"},
		"no host":      {postgresTestSecret, "postgres://faultbox:hunter2@/postgres"},
		"no user":      {postgresTestSecret, "postgres://db/postgres"},
		"unparsable":   {postgresTestSecret, "postgres://faultbox:hunter2%zz@db/postgres"},
	} {
		t.Run(name, func(t *testing.T) {
			err := seedPostgres(t.Context(), st, tc.secret, tc.endpoint)
			if err == nil || strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("error = %v", err)
			}
		})
	}
	if targets, err := st.PostgresStatuses(t.Context()); err != nil || len(targets) != 0 {
		t.Fatalf("%d servers saved, %v", len(targets), err)
	}
}

func TestSeedPostgresRefusesTheWrongUser(t *testing.T) {
	st, db := testutil.OpenStore(t), testutil.NewFakePostgres(t)
	db.Answer(func(a *testutil.PostgresAnswers) { a.Rows["roles"] = [][]any{{"superuser", ""}} })
	if err := seedPostgres(t.Context(), st, postgresTestSecret, db.URL); err == nil || !strings.Contains(err.Error(), "more than monitor") {
		t.Fatalf("error = %v", err)
	}
	if targets, err := st.PostgresStatuses(t.Context()); err != nil || len(targets) != 0 {
		t.Fatalf("%d servers saved, %v", len(targets), err)
	}
}

// The demo servers show every state of the pages at any time of day, and
// seeding them again neither fails nor doubles their history.
func TestSeededPostgresFillsThePages(t *testing.T) {
	midnight := time.Now().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	for _, hour := range []int{3, 15} {
		t.Run(strconv.Itoa(hour), func(t *testing.T) {
			ctx := t.Context()
			now := midnight.Add(time.Duration(hour) * time.Hour)
			st := testutil.OpenStore(t)
			rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: deterministic demo data, not security
			servers, checks, err := seedPostgresDemo(ctx, st, rng, postgresTestSecret, now, 7)
			if err != nil || servers != len(postgresSpecs) || checks < 4*7*280 {
				t.Fatalf("%d servers, %d checks, %v", servers, checks, err)
			}
			statuses, err := st.PostgresStatuses(ctx)
			if err != nil {
				t.Fatal(err)
			}
			seen := map[string]bool{}
			for _, s := range statuses {
				if s.State == nil || s.State.Connections <= 0 || s.State.SizeBytes <= 0 || len(s.State.Clients) == 0 || s.Target.AlertEnabled {
					t.Fatalf("%s: %+v", s.Target.Name, s)
				}
				seen["failing"] = seen["failing"] || s.Target.LastError != ""
				seen["paused"] = seen["paused"] || !s.Target.Enabled
				seen["replica"] = seen["replica"] || s.State.Replica
				seen["blocked"] = seen["blocked"] || (s.State.Blocked > 0 && len(s.State.Sessions) > 1)
				seen["over 90%"] = seen["over 90%"] || s.State.Percent() >= 90
				if sizes, err := st.PostgresSizes(ctx, s.Target.ID, 30); err != nil || len(sizes) != 3 {
					t.Errorf("%s: sizes %+v, %v", s.Target.Name, sizes, err)
				}
			}
			for _, state := range []string{"failing", "paused", "replica", "blocked", "over 90%"} {
				if !seen[state] {
					t.Errorf("no server is %s", state)
				}
			}
			if servers, checks, err := seedPostgresDemo(ctx, st, rng, postgresTestSecret, now, 7); err != nil || servers != 0 || checks != 0 {
				t.Errorf("seeding again: %d servers, %d checks, %v", servers, checks, err)
			}
		})
	}
}

func TestSettingPrefersTheEnvironment(t *testing.T) {
	file := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(file, []byte("# SEED_TEST_A=comment\r\nSEED_TEST_A=\"a=b\"\r\nSEED_TEST_B=file\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SEED_TEST_B", "env")
	for name, want := range map[string]string{"SEED_TEST_A": "a=b", "SEED_TEST_B": "env", "SEED_TEST_C": ""} {
		if got := setting(name, file); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if got := setting("SEED_TEST_A", file+".missing"); got != "" {
		t.Errorf("missing file gave %q", got)
	}
}
