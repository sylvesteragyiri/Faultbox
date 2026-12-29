package pgmon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
)

// These tests need a real server that can be thrown away: they create and
// drop roles and databases whose names start with fbt_. CI runs them against
// the oldest and the newest supported version.
//
//	FAULTBOX_TEST_POSTGRES_URL=postgres://postgres:…@localhost/postgres?sslmode=disable go test -run TestLive ./internal/pgmon/
type liveServer struct {
	t     *testing.T
	admin *sql.DB
	url   *url.URL
}

func live(t *testing.T) *liveServer {
	t.Helper()
	raw := os.Getenv("FAULTBOX_TEST_POSTGRES_URL")
	if raw == "" {
		t.Skip("set FAULTBOX_TEST_POSTGRES_URL to a superuser of a throwaway server to run")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal("FAULTBOX_TEST_POSTGRES_URL is not a URL")
	}
	s := &liveServer{t: t, url: u}
	s.admin = s.open(raw)
	return s
}

// open connects without Inspect's rules, for the test's own sessions.
func (s *liveServer) open(raw string) *sql.DB {
	s.t.Helper()
	cfg, err := parseURL(raw)
	if err != nil {
		s.t.Fatal(err)
	}
	cfg.Runtime = nil
	cfg.ApplicationName = "fbt"
	connector, err := pq.NewConnectorConfig(cfg)
	if err != nil {
		s.t.Fatal(err)
	}
	db := sql.OpenDB(connector)
	s.t.Cleanup(func() { _ = db.Close() })
	return db
}

func (s *liveServer) exec(db *sql.DB, statements ...string) {
	s.t.Helper()
	for _, q := range statements {
		if _, err := db.ExecContext(context.Background(), q); err != nil { // also runs in cleanups
			s.t.Fatalf("%s: %v", q, err)
		}
	}
}

func (s *liveServer) as(role, database string) string {
	u := *s.url
	u.User, u.Path = url.UserPassword(role, "fbt-password"), "/"+database
	return u.String()
}

// role creates a login that is dropped at the end, and returns its name.
func (s *liveServer) role(name, options string, grants ...string) string {
	s.t.Helper()
	name = "fbt_" + name
	s.exec(s.admin, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD 'fbt-password' %s", name, options), "GRANT pg_read_all_stats TO "+name)
	s.t.Cleanup(func() { s.exec(s.admin, "DROP ROLE "+name) })
	for _, g := range grants {
		s.exec(s.admin, fmt.Sprintf("GRANT %s TO %s", g, name))
	}
	return name
}

func (s *liveServer) database(name string) *sql.DB {
	s.t.Helper()
	s.exec(s.admin, "CREATE DATABASE "+name)
	s.t.Cleanup(func() { s.exec(s.admin, "DROP DATABASE "+name+" WITH (FORCE)") })
	return s.open(s.as(s.url.User.Username(), name)) // with the wrong password on servers that check it
}

var everything = Want{Sizes: true, Tables: true}

func TestLiveMonitoringUsersAreAccepted(t *testing.T) {
	s := live(t)
	for _, role := range []string{
		s.role("plain", "CONNECTION LIMIT 3"),
		s.role("monitor", "", "pg_monitor"),
		s.role("connect", "", "CONNECT, TEMPORARY ON DATABASE postgres"),
	} {
		r, err := Inspect(t.Context(), s.as(role, "postgres"), everything)
		if err != nil {
			t.Errorf("%s: %v %+v", role, err, err)
			continue
		}
		st := r.State
		if st.Version == "" || st.MaxConnections <= 0 || st.StartedAt.IsZero() || st.Replica || len(r.counters) < 3 || len(r.Sizes) == 0 || st.SizeBytes <= 0 {
			t.Errorf("%s: incomplete reading: %+v", role, st)
		}
	}
	s.exec(s.admin, "REVOKE ALL ON DATABASE postgres FROM fbt_connect")
}

func TestLiveUsersWithMoreRightsAreRefused(t *testing.T) {
	s := live(t)
	other := s.database("fbt_other")
	s.exec(s.admin, "CREATE ROLE fbt_boss SUPERUSER", "CREATE ROLE fbt_middle", "GRANT pg_write_all_data TO fbt_middle")
	t.Cleanup(func() { s.exec(s.admin, "DROP ROLE fbt_boss", "DROP ROLE fbt_middle") })
	owner := s.role("owner", "")
	s.exec(other, "CREATE TABLE owned (a int)", "ALTER TABLE owned OWNER TO "+owner, "CREATE TABLE granted (a int)")
	granted := s.role("granted", "")
	s.exec(other, "GRANT SELECT ON granted TO "+granted)
	t.Cleanup(func() { s.exec(other, "DROP TABLE owned", "DROP TABLE granted") })

	for role, want := range map[string]Finding{
		s.role("super", "SUPERUSER"):                           {Kind: canSuperuser},
		s.role("as_super", "", "fbt_boss"):                     {Kind: canSuperuser},
		s.role("createrole", "CREATEROLE"):                     {canAdminister, "create roles"},
		s.role("createdb", "CREATEDB"):                         {canAdminister, "create databases"},
		s.role("replication", "REPLICATION"):                   {canAdminister, "copy the whole server by replication"},
		s.role("bypassrls", "BYPASSRLS"):                       {canAdminister, "bypass row security"},
		s.role("reader", "", "pg_read_all_data"):               {isMember, "pg_read_all_data"},
		s.role("signal", "", "pg_signal_backend"):              {isMember, "pg_signal_backend"},
		s.role("program", "", "pg_execute_server_program"):     {isMember, "pg_execute_server_program"},
		s.role("nested", "", "fbt_middle"):                     {isMember, "pg_write_all_data"},
		s.role("noinherit", "NOINHERIT", "fbt_middle"):         {isMember, "fbt_middle"},
		s.role("dbcreate", "", "CREATE ON DATABASE fbt_other"): {createsSchemas, "fbt_other"},
		owner:   {Kind: ownsObjects},
		granted: {Kind: hasGrants},
	} {
		// Every one is refused without the check of tables, so at every check.
		_, err := Inspect(t.Context(), s.as(role, "postgres"), Want{})
		var rights *RightsError
		if !errors.As(err, &rights) || !slices.Contains(rights.Findings, want) || rights.ByPublic() != (want.Kind == createsSchemas) {
			t.Errorf("%s: %v %+v, want %+v", role, err, rights, want)
		}
	}
	s.exec(s.admin, "REVOKE CREATE ON DATABASE fbt_other FROM fbt_dbcreate")
}

func TestLiveRightsOfEveryoneAreFound(t *testing.T) {
	s := live(t)
	db := s.database("fbt_public")
	role := s.role("public", "")
	endpoint := s.as(role, "fbt_public")
	if _, err := Inspect(t.Context(), endpoint, everything); err != nil {
		t.Fatalf("an empty database: %v", err)
	}
	// As on servers from before PostgreSQL 15.
	s.exec(db, "GRANT CREATE ON SCHEMA public TO PUBLIC", "CREATE TABLE invoices (a int, b int)", "GRANT SELECT (b) ON invoices TO PUBLIC")
	_, err := Inspect(t.Context(), endpoint, everything)
	var rights *RightsError
	if !errors.As(err, &rights) || len(rights.Findings) != 2 || !rights.ByPublic() {
		t.Fatalf("%v %+v", err, rights)
	}
	if strings.Contains(err.Error(), "invoices") {
		t.Error("the stored reason names a table")
	}
	// The suggested statements are what it takes.
	s.exec(db, strings.Split(rights.Fix(), "\n")...)
	if _, err := Inspect(t.Context(), endpoint, everything); err != nil {
		t.Fatalf("after the fix: %v", err)
	}
}

func TestLiveUserWithoutStatistics(t *testing.T) {
	s := live(t)
	role := s.role("blind", "")
	s.exec(s.admin, "REVOKE pg_read_all_stats FROM "+role)
	if _, err := Inspect(t.Context(), s.as(role, "postgres"), everything); !errors.Is(err, errNoStats) {
		t.Fatalf("err = %v", err)
	}
	if _, err := Inspect(t.Context(), s.as(role, "fbt_missing"), everything); err == nil || !strings.Contains(err.Error(), "doesn't exist") {
		t.Fatalf("missing database: %v", err)
	}
}

func TestLiveBlockedSessionsAndSecrets(t *testing.T) {
	s := live(t)
	ctx := t.Context()
	db := s.database("fbt_locks")
	role := s.role("locks", "")
	s.exec(db, "CREATE TABLE accounts (id int, email text)", "INSERT INTO accounts VALUES (1, 'a')")
	holder, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	tx, err := holder.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }() // otherwise a failed test waits for the blocked session forever
	if _, err := tx.ExecContext(ctx, "UPDATE accounts SET email = 'hunter2' WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := db.ExecContext(ctx, "UPDATE accounts SET email = 'hunter2@example.com' WHERE id = 1 /* hunter2 */")
		done <- err
	}()
	var r Reading
	for deadline := time.Now().Add(10 * time.Second); r.State.Blocked == 0 || r.State.LongestBlockedMs == 0; {
		if time.Now().After(deadline) {
			t.Fatalf("no blocked session was found: %+v", r.State)
		}
		if r, err = Inspect(ctx, s.as(role, "postgres"), Want{}); err != nil {
			t.Fatal(err)
		}
	}
	list := r.State.Sessions
	if len(list) != 2 || !list[0].Waiting || list[0].WaitingMs <= 0 || list[1].Waiting || !slices.Equal(list[0].BlockedBy, []int64{list[1].PID}) ||
		list[1].State != "idle in transaction" || list[0].Database != "fbt_locks" || list[0].Application != "fbt" {
		t.Fatalf("sessions = %+v", list)
	}
	if list[0].Query != "UPDATE accounts SET email = ? WHERE id = ?" || strings.Contains(fmt.Sprint(r), "hunter2") {
		t.Fatalf("query = %q", list[0].Query)
	}
	if r.State.Connections < 2 || r.State.IdleInTransaction != 1 || len(r.State.Clients) == 0 {
		t.Errorf("state = %+v", r.State)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLiveFullServerIsNotUnreachable(t *testing.T) {
	s := live(t)
	var limit int
	if err := s.admin.QueryRowContext(t.Context(), "SELECT current_setting('max_connections')::int").Scan(&limit); err != nil {
		t.Fatal(err)
	}
	if limit > 200 {
		t.Skip("max_connections is too high to fill")
	}
	role, limited := s.role("full", ""), s.role("limited", "CONNECTION LIMIT 0")
	if _, err := Inspect(t.Context(), s.as(limited, "postgres"), Want{}); err == nil || errors.Is(err, ServerFull) || !strings.Contains(err.Error(), "own connection limit") {
		t.Errorf("at its own limit: %v", err)
	}
	crowd := s.open(s.as(role, "postgres"))
	for range limit {
		c, err := crowd.Conn(t.Context())
		if err != nil {
			break
		}
		defer func() { _ = c.Close() }()
	}
	if _, err := Inspect(t.Context(), s.as(role, "postgres"), Want{}); !errors.Is(err, ServerFull) {
		t.Fatalf("err = %v", err)
	}
}
