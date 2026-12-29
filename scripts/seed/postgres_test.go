package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	for _, endpoint := range []string{
		"postgres://faultbox:hunter2@db:5432/postgres?sslmode=require",
		"postgres://faultbox:hunter3@db:5432/postgres?sslmode=require",
	} {
		if err := seedPostgres(ctx, st, postgresTestSecret, endpoint); err != nil {
			t.Fatal(err)
		}
		targets, err := st.PostgresTargets(ctx)
		if err != nil || len(targets) != 1 || targets[0].Name != postgresName || !targets[0].Enabled {
			t.Fatalf("targets = %d, %v", len(targets), err)
		}
		if bytes.Contains(targets[0].Endpoint, []byte("hunter")) {
			t.Fatal("the password is stored in the clear")
		}
		if plain, err := auth.Unseal(keys.Encryption, targets[0].Endpoint); err != nil || string(plain) != endpoint {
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
	if targets, err := st.PostgresTargets(t.Context()); err != nil || len(targets) != 0 {
		t.Fatalf("%d servers saved, %v", len(targets), err)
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
