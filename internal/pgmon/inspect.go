package pgmon

import (
	"context"
	"database/sql"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/lib/pq"

	"github.com/sylvesteragyiri/faultbox/internal/netguard"
	"github.com/sylvesteragyiri/faultbox/internal/sqlmask"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

const (
	checkTimeout  = 10 * time.Second // for one server, from connecting to the last answer
	dialTimeout   = 3 * time.Second
	maxSessions   = 20 // stuck ones kept per check
	readSessions  = 50 // and read, as some may belong to ignored applications
	maxClients    = 10
	maxDatabases  = 100
	maxQueryBytes = 1000
	maxNameLen    = 100
)

// Want is what a check reads besides the figures: neither is needed, or cheap
// enough, every minute.
type Want struct {
	Sizes  bool // of the databases
	Tables bool // whether the user can use any table of the connected database
}

// counters are a database's totals since its statistics were last reset.
type counters struct {
	commits, rollbacks, hit, read, temp, deadlocks int64
	reset                                          int64 // when, in ms; 0 for never
}

// Reading is what a check found.
type Reading struct {
	State store.PostgresState
	Sizes []store.PostgresSize // nil when not asked for, or not available

	sessions []store.PostgresSession // more than State keeps
	counters map[string]counters     // by database
}

const serverSQL = `/* faultbox:server */
SELECT current_setting('server_version'), (extract(epoch FROM pg_postmaster_start_time()) * 1000)::bigint, pg_is_in_recovery(),
       current_setting('max_connections')::bigint, pg_has_role(current_user, 'pg_read_all_stats', 'USAGE')`

const activitySQL = `/* faultbox:activity */
SELECT count(*), count(*) FILTER (WHERE state = 'active'), count(*) FILTER (WHERE state = 'idle'),
       count(*) FILTER (WHERE state LIKE 'idle in transaction%'),
       coalesce(max(extract(epoch FROM clock_timestamp() - query_start) * 1000) FILTER (WHERE state = 'active'), 0)::bigint,
       coalesce(max(extract(epoch FROM clock_timestamp() - xact_start) * 1000), 0)::bigint,
       count(*) FILTER (WHERE wait_event_type = 'Lock')
  FROM pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()`

const clientsSQL = `/* faultbox:clients */
SELECT coalesce(usename::text, ''), coalesce(application_name, ''), coalesce(datname::text, ''), count(*)
  FROM pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()
 GROUP BY 1, 2, 3 ORDER BY 4 DESC, 1, 2, 3 LIMIT 10`

// sessionsSQL reads transactions open for 30 seconds, sessions that wait for
// a lock, and the ones they wait for. pg_blocking_pids briefly locks the
// server's lock table, so it is only asked about sessions that wait.
const sessionsSQL = `/* faultbox:sessions */
WITH s AS MATERIALIZED (
  SELECT pid, datname, usename, application_name, state, wait_event_type = 'Lock' AS waiting, left(query, 1000) AS query,
         CASE WHEN state = 'active' THEN extract(epoch FROM clock_timestamp() - query_start) * 1000 END AS query_ms,
         extract(epoch FROM clock_timestamp() - xact_start) * 1000 AS xact_ms,
         CASE WHEN wait_event_type = 'Lock' THEN pg_blocking_pids(pid) END AS blockers
    FROM pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid())
SELECT s.pid, coalesce(s.datname::text, ''), coalesce(s.usename::text, ''), coalesce(s.application_name, ''), coalesce(s.state, ''),
       coalesce(s.waiting, false), greatest(coalesce(s.query_ms, 0), 0)::bigint, greatest(coalesce(s.xact_ms, 0), 0)::bigint,
       greatest(coalesce((SELECT extract(epoch FROM clock_timestamp() - min(l.waitstart)) * 1000 FROM pg_locks l
                           WHERE s.waiting AND l.pid = s.pid AND NOT l.granted), 0), 0)::bigint,
       coalesce(array_to_string(s.blockers, ','), ''), coalesce(s.query, '')
  FROM s
 WHERE s.waiting OR s.xact_ms >= 30000 OR s.pid IN (SELECT unnest(blockers) FROM s)
 ORDER BY coalesce(s.waiting, false) DESC, s.xact_ms DESC NULLS LAST LIMIT 50`

const countersSQL = `/* faultbox:counters */
SELECT datname::text, xact_commit, xact_rollback, blks_hit, blks_read, temp_bytes, deadlocks, coalesce((extract(epoch FROM stats_reset) * 1000)::bigint, 0)
  FROM pg_stat_database WHERE datname IS NOT NULL`

const sizesSQL = `/* faultbox:sizes */
SELECT datname::text, pg_database_size(oid) FROM pg_database WHERE datallowconn AND NOT datistemplate ORDER BY 2 DESC, 1 LIMIT 100`

// Inspect connects to a server once and reads its figures. Its errors are
// Problems, or a *RightsError when the user could do more than that.
func Inspect(ctx context.Context, endpoint string, want Want) (Reading, error) {
	r, err := inspect(ctx, endpoint, want)
	if err != nil {
		return Reading{}, explain(err)
	}
	return r, nil
}

func inspect(ctx context.Context, endpoint string, want Want) (Reading, error) {
	cfg, err := parseURL(endpoint)
	if err != nil {
		return Reading{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	connector, err := pq.NewConnectorConfig(cfg)
	if err != nil {
		return Reading{}, err
	}
	connector.Dialer(dialer{ctx})
	db := sql.OpenDB(connector)
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(ctx)
	if err != nil {
		return Reading{}, timedOut(ctx, err)
	}
	defer func() { _ = conn.Close() }()
	r, err := read(ctx, conn, want)
	return r, timedOut(ctx, err)
}

// timedOut names the real reason when the time ran out: the driver may only
// report that its connection is gone.
func timedOut(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func read(ctx context.Context, conn *sql.Conn, want Want) (Reading, error) {
	var r Reading
	if err := checkRights(ctx, conn, want.Tables); err != nil {
		return r, err
	}
	s := &r.State
	var started int64
	var sees bool
	if err := conn.QueryRowContext(ctx, serverSQL).Scan(&s.Version, &started, &s.Replica, &s.MaxConnections, &sees); err != nil {
		return r, err
	}
	if !sees {
		return r, errNoStats
	}
	s.Version, _, _ = strings.Cut(clean(s.Version), " ") // "17.12 (Debian 17.12-0+deb13u1)"
	s.StartedAt = time.UnixMilli(started).UTC()
	if err := conn.QueryRowContext(ctx, activitySQL).Scan(&s.Connections, &s.Active, &s.Idle, &s.IdleInTransaction, &s.LongestQueryMs, &s.LongestTxMs, &s.Blocked); err != nil {
		return r, err
	}
	s.LongestQueryMs, s.LongestTxMs = max(0, s.LongestQueryMs), max(0, s.LongestTxMs)
	if err := readClients(ctx, conn, s); err != nil {
		return r, err
	}
	if err := readSessionList(ctx, conn, &r); err != nil {
		return r, err
	}
	if err := readCounters(ctx, conn, &r); err != nil {
		return r, err
	}
	if want.Sizes {
		// A database dropped at this moment, or a slow disk, is no reason to
		// lose the rest. The sizes come with a later check.
		if sizes, err := readSizes(ctx, conn); err == nil {
			r.Sizes = sizes
			for _, d := range sizes {
				s.SizeBytes += d.Bytes
			}
		}
	}
	return r, nil
}

func readClients(ctx context.Context, conn *sql.Conn, s *store.PostgresState) error {
	rows, err := conn.QueryContext(ctx, clientsSQL)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() && len(s.Clients) < maxClients {
		var c store.PostgresClient
		if err := rows.Scan(&c.User, &c.Application, &c.Database, &c.Connections); err != nil {
			return err
		}
		c.User, c.Application, c.Database = clean(c.User), clean(c.Application), clean(c.Database)
		s.Clients = append(s.Clients, c)
	}
	return rows.Err()
}

func readSessionList(ctx context.Context, conn *sql.Conn, r *Reading) error {
	rows, err := conn.QueryContext(ctx, sessionsSQL)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() && len(r.sessions) < readSessions {
		var p store.PostgresSession
		var blockers, query string
		if err := rows.Scan(&p.PID, &p.Database, &p.User, &p.Application, &p.State, &p.Waiting, &p.QueryMs, &p.TransactionMs, &p.WaitingMs, &blockers, &query); err != nil {
			return err
		}
		p.Database, p.User, p.Application, p.State = clean(p.Database), clean(p.User), clean(p.Application), clean(p.State)
		p.Query = maskQuery(query)
		for pid := range strings.SplitSeq(blockers, ",") {
			// A lock held by a prepared transaction has no session: 0.
			if n, err := strconv.ParseInt(pid, 10, 64); err == nil && n > 0 && len(p.BlockedBy) < 5 {
				p.BlockedBy = append(p.BlockedBy, n)
			}
		}
		r.State.LongestBlockedMs = max(r.State.LongestBlockedMs, p.WaitingMs)
		r.sessions = append(r.sessions, p)
	}
	r.State.Sessions = r.sessions[:min(len(r.sessions), maxSessions)]
	return rows.Err()
}

func readCounters(ctx context.Context, conn *sql.Conn, r *Reading) error {
	rows, err := conn.QueryContext(ctx, countersSQL)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	r.counters = map[string]counters{}
	for rows.Next() {
		var name string
		var c counters
		if err := rows.Scan(&name, &c.commits, &c.rollbacks, &c.hit, &c.read, &c.temp, &c.deadlocks, &c.reset); err != nil {
			return err
		}
		r.counters[name] = c
	}
	return rows.Err()
}

func readSizes(ctx context.Context, conn *sql.Conn) ([]store.PostgresSize, error) {
	rows, err := conn.QueryContext(ctx, sizesSQL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []store.PostgresSize{}
	for rows.Next() && len(out) < maxDatabases {
		var d store.PostgresSize
		if err := rows.Scan(&d.Database, &d.Bytes); err != nil {
			return nil, err
		}
		d.Database = clean(d.Database)
		out = append(out, d)
	}
	return out, rows.Err()
}

// maskQuery takes the values out of a statement. A very long one is masked as
// far as the server returned it.
func maskQuery(s string) string {
	return strings.ToValidUTF8(sqlmask.MaskPostgres(s[:min(len(s), 4*maxQueryBytes)]), "")
}

// clean bounds a name chosen by someone else and drops control characters.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > maxNameLen {
		return string(r[:maxNameLen-1]) + "…"
	}
	return s
}

// dialer connects to allowed addresses only. Closing the connection when ctx
// ends also stops a server that never finishes the login.
type dialer struct{ ctx context.Context } // of the check it is for

// Dial is part of pq.Dialer.
func (d dialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(d.ctx, network, address)
}

// DialTimeout is part of pq.Dialer.
func (d dialer) DialTimeout(network, address string, _ time.Duration) (net.Conn, error) {
	return d.DialContext(d.ctx, network, address)
}

// DialContext connects within dialTimeout.
func (d dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	nd := net.Dialer{Timeout: dialTimeout, Control: netguard.CheckAddress}
	conn, err := nd.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	context.AfterFunc(d.ctx, func() { _ = conn.Close() })
	return conn, nil
}
