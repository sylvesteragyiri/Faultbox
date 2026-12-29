package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// postgresName is what the server at FAULTBOX_SEED_POSTGRES_URL is called.
const postgresName = "Development PostgreSQL"

// seedPostgres saves the PostgreSQL server at endpoint, sealed with the key
// the server derives from secret. Doing it again replaces the saved URL, for
// example after a new password. It doesn't connect. Errors never contain the
// URL: it holds a password.
func seedPostgres(ctx context.Context, st *store.Store, secret, endpoint string) error {
	if len(secret) < 32 {
		return errors.New("FAULTBOX_SECRET must be set to the server's secret (at least 32 bytes), or Faultbox couldn't read the URL")
	}
	if endpoint == "" {
		return errors.New("FAULTBOX_SEED_POSTGRES_URL is not set (see .env.example)")
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() == "" || u.User.Username() == "" {
		return errors.New("FAULTBOX_SEED_POSTGRES_URL must look like postgres://user:password@host:5432/postgres")
	}
	keys, err := auth.DeriveKeys([]byte(secret))
	if err != nil {
		return fmt.Errorf("derive the encryption key: %w", err)
	}
	sealed, err := auth.Seal(keys.Encryption, []byte(endpoint))
	if err != nil {
		return fmt.Errorf("encrypt the URL: %w", err)
	}
	targets, err := st.PostgresTargets(ctx)
	if err != nil {
		return err
	}
	target := store.PostgresTarget{Name: postgresName, Enabled: true}
	for _, t := range targets {
		if t.Name == postgresName {
			target = t
		}
	}
	target.Endpoint = sealed
	_, err = st.SavePostgresTarget(ctx, target)
	return err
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
