-- PostgreSQL servers to monitor and what their checks find (internal/pgmon):
-- the latest figures on the server's row, history in 5-minute steps, database
-- sizes per day, and what was alerted about. The connection URL is sealed like
-- a Redis server's (redis_targets).
--
-- Retention: samples and sizes follow the issue retention.

-- +goose Up
CREATE TABLE postgres_targets (
    id                     INTEGER PRIMARY KEY,
    name                   TEXT    NOT NULL UNIQUE,
    endpoint               BLOB    NOT NULL,
    enabled                INTEGER NOT NULL DEFAULT 1,
    alert_enabled          INTEGER NOT NULL DEFAULT 0,
    -- Alert limits in minutes; 0 = off. Sessions of the applications in
    -- ignore_apps (comma-separated) may run long: backups do.
    stuck_minutes          INTEGER NOT NULL DEFAULT 5,
    blocked_minutes        INTEGER NOT NULL DEFAULT 1,
    ignore_apps            TEXT    NOT NULL DEFAULT 'pg_dump',
    created_at             INTEGER NOT NULL,
    updated_at             INTEGER NOT NULL,
    last_checked_at        INTEGER,
    last_error             TEXT    NOT NULL DEFAULT '',
    failures               INTEGER NOT NULL DEFAULT 0,     -- failed checks in a row
    succeeded_at           INTEGER,                        -- the check the figures below are from
    version                TEXT    NOT NULL DEFAULT '',
    started_at             INTEGER NOT NULL DEFAULT 0,
    replica                INTEGER NOT NULL DEFAULT 0,
    max_connections        INTEGER NOT NULL DEFAULT 0,
    connections            INTEGER NOT NULL DEFAULT 0,     -- without Faultbox's own
    active                 INTEGER NOT NULL DEFAULT 0,
    idle                   INTEGER NOT NULL DEFAULT 0,
    idle_in_transaction    INTEGER NOT NULL DEFAULT 0,
    longest_query_ms       INTEGER NOT NULL DEFAULT 0,
    longest_transaction_ms INTEGER NOT NULL DEFAULT 0,
    longest_blocked_ms     INTEGER NOT NULL DEFAULT 0,
    blocked                INTEGER NOT NULL DEFAULT 0,
    size_bytes             INTEGER NOT NULL DEFAULT 0,     -- all databases, read hourly
    sessions               TEXT    NOT NULL DEFAULT '[]',  -- JSON: stuck ones, queries masked
    clients                TEXT    NOT NULL DEFAULT '[]'   -- JSON: who holds the connections
);

-- WITHOUT ROWID keeps a server's history together on disk: reading 30 days of
-- 20 servers is several times faster than through an index.
CREATE TABLE postgres_samples (
    target_id              INTEGER NOT NULL REFERENCES postgres_targets (id) ON DELETE CASCADE,
    period                 INTEGER NOT NULL,  -- start of the 5 minutes
    checks                 INTEGER NOT NULL,  -- successful ones, or that found the server full
    -- the highest of the period
    connections            INTEGER NOT NULL,
    active                 INTEGER NOT NULL,
    idle                   INTEGER NOT NULL,
    idle_in_transaction    INTEGER NOT NULL,
    max_connections        INTEGER NOT NULL,
    longest_query_ms       INTEGER NOT NULL,
    longest_transaction_ms INTEGER NOT NULL,
    blocked                INTEGER NOT NULL,
    size_bytes             INTEGER NOT NULL,
    -- counted over covered_ms
    covered_ms             INTEGER NOT NULL,
    commits                INTEGER NOT NULL,
    rollbacks              INTEGER NOT NULL,
    blocks_hit             INTEGER NOT NULL,
    blocks_read            INTEGER NOT NULL,
    temp_bytes             INTEGER NOT NULL,
    deadlocks              INTEGER NOT NULL,
    PRIMARY KEY (target_id, period)
) WITHOUT ROWID;
CREATE INDEX idx_postgres_samples_period ON postgres_samples (period);

CREATE TABLE postgres_database_sizes (
    target_id  INTEGER NOT NULL REFERENCES postgres_targets (id) ON DELETE CASCADE,
    day        INTEGER NOT NULL,
    database   TEXT    NOT NULL,
    size_bytes INTEGER NOT NULL,
    PRIMARY KEY (target_id, day, database)
) WITHOUT ROWID;
CREATE INDEX idx_postgres_database_sizes_day ON postgres_database_sizes (day);

CREATE TABLE postgres_alerts (
    target_id  INTEGER NOT NULL REFERENCES postgres_targets (id) ON DELETE CASCADE,
    rule       TEXT    NOT NULL CHECK (rule IN ('unreachable', 'connections', 'stuck', 'blocked')),
    level      INTEGER NOT NULL,              -- percent for connections, otherwise 1
    active     INTEGER NOT NULL,              -- 1 while the problem lasts
    alerted_at INTEGER NOT NULL,
    cleared_at INTEGER,                       -- when it ended
    PRIMARY KEY (target_id, rule)
) WITHOUT ROWID;

-- +goose Down
DROP TABLE postgres_alerts;
DROP TABLE postgres_database_sizes;
DROP TABLE postgres_samples;
DROP TABLE postgres_targets;
