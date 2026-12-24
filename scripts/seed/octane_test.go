package main

import (
	"database/sql"
	"math/rand/v2"
	"path/filepath"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// The seeded history must pass the API's validation and leave the Octane page
// with something in every part: counters over the whole period, stuck,
// abandoned and crashed requests, a leak and requests running right now.
func TestSeededOctaneWorkersFillThePage(t *testing.T) {
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "seed.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := ensureProjects(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: deterministic demo data, not security
	sim, reports, err := seedOctane(t.Context(), st, rng, 7)
	if err != nil {
		t.Fatal(err)
	}
	if reports < 7*24 || reports > 7*24+2 {
		t.Errorf("%d reports for 7 days", reports)
	}
	if err := sim.send(t.Context(), st, time.Now().UTC().Add(time.Minute)); err != nil {
		t.Fatalf("the next live report: %v", err)
	}
	st.SetClock(time.Now)

	db := readOnly(t, st)
	for what, query := range map[string]string{
		"hours counted":           `SELECT COUNT(DISTINCT hour) >= 7 * 24 FROM octane_hourly_counts`,
		"minutes with all busy":   `SELECT SUM(saturated) > 0 FROM octane_hourly_counts`,
		"clean stops":             `SELECT SUM(stops) > 0 FROM octane_hourly_counts`,
		"crashes":                 `SELECT SUM(crashes) > 0 FROM octane_hourly_counts`,
		"a crashed request":       `SELECT COUNT(*) > 0 FROM octane_requests WHERE ended = 'crashed'`,
		"an abandoned stream":     `SELECT SUM(abandoned) > 0 FROM octane_hourly_counts`,
		"a request running now":   `SELECT COUNT(*) > 0 FROM octane_requests WHERE ended = 'running' AND stuck = 1`,
		"a leak on web-2":         `SELECT COUNT(*) > 0 FROM octane_workers WHERE leak > 0 AND host = 'web-2'`,
		"all busy today":          `SELECT SUM(saturated) > 0 FROM octane_hourly_counts WHERE hour > (unixepoch() - 86400) * 1000`,
		"no leak on web-1":        `SELECT COUNT(*) = 0 FROM octane_workers WHERE leak > 0 AND host = 'web-1'`,
		"twelve workers now":      `SELECT COUNT(*) = 12 FROM octane_workers WHERE state IN ('idle', 'busy')`,
		"busy workers add up":     `SELECT (SELECT SUM(busy) FROM octane_hosts) = COUNT(*) FROM octane_workers WHERE state = 'busy'`,
		"history isn't all today": `SELECT MIN(started_at) < (unixepoch() - 6 * 86400) * 1000 FROM octane_requests`,
	} {
		var ok bool
		if err := db.QueryRowContext(t.Context(), query).Scan(&ok); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if !ok {
			t.Errorf("missing: %s", what)
		}
	}
}

func readOnly(t *testing.T, st *store.Store) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(st.Path())+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}
