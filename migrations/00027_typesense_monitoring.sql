-- Typesense servers to monitor and what their checks find (internal/tsmon):
-- the latest figures on the server's row, history in 5-minute steps, and what
-- was alerted about. The address and API key are sealed together, like a
-- PostgreSQL server's URL (postgres_targets).
--
-- Retention: samples follow the issue retention.

-- +goose Up
CREATE TABLE typesense_targets (
    id               INTEGER PRIMARY KEY,
    name             TEXT    NOT NULL UNIQUE,
    endpoint         BLOB    NOT NULL,
    enabled          INTEGER NOT NULL DEFAULT 1,
    alert_enabled    INTEGER NOT NULL DEFAULT 0,
    memory_limit     INTEGER NOT NULL DEFAULT 0,  -- bytes Typesense may use; 0 = the whole machine
    slow_search_ms   INTEGER NOT NULL DEFAULT 0,  -- alert limit; 0 = off
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL,
    last_checked_at  INTEGER,
    last_error       TEXT    NOT NULL DEFAULT '',
    -- in a row: checks that failed, that found it unhealthy, and with slow searches
    failures         INTEGER NOT NULL DEFAULT 0,
    unhealthy_checks INTEGER NOT NULL DEFAULT 0,
    slow_checks      INTEGER NOT NULL DEFAULT 0,
    succeeded_at     INTEGER,                     -- the check the state is from
    state            TEXT    NOT NULL DEFAULT ''  -- JSON: store.TypesenseState
);

-- The highest figures of each step; -1 = unknown. WITHOUT ROWID keeps a
-- server's history together on disk, as for postgres_samples.
CREATE TABLE typesense_samples (
    target_id      INTEGER NOT NULL REFERENCES typesense_targets (id) ON DELETE CASCADE,
    period         INTEGER NOT NULL,  -- start of the 5 minutes
    checks         INTEGER NOT NULL,  -- answered ones
    unhealthy      INTEGER NOT NULL,  -- how many of them found a problem
    memory_percent INTEGER NOT NULL,  -- of the memory limit or the machine
    memory_used    INTEGER NOT NULL,  -- bytes, of the machine
    memory_total   INTEGER NOT NULL,
    process_memory INTEGER NOT NULL,  -- bytes, of Typesense itself
    swap_used      INTEGER NOT NULL,
    disk_percent   INTEGER NOT NULL,
    disk_used      INTEGER NOT NULL,
    disk_total     INTEGER NOT NULL,
    cpu_percent    INTEGER NOT NULL,
    search_rate    INTEGER NOT NULL,  -- per second, in tenths
    search_us      INTEGER NOT NULL,  -- average time in microseconds; -1 without searches
    write_rate     INTEGER NOT NULL,
    write_us       INTEGER NOT NULL,
    queued_writes  INTEGER NOT NULL,
    PRIMARY KEY (target_id, period)
) WITHOUT ROWID;
CREATE INDEX idx_typesense_samples_period ON typesense_samples (period);

CREATE TABLE typesense_alerts (
    target_id  INTEGER NOT NULL REFERENCES typesense_targets (id) ON DELETE CASCADE,
    rule       TEXT    NOT NULL CHECK (rule IN ('unreachable', 'unhealthy', 'memory', 'disk', 'slow')),
    level      INTEGER NOT NULL,              -- percent for memory and disk, 2 for unhealthy without room, otherwise 1
    active     INTEGER NOT NULL,              -- 1 while the problem lasts
    alerted_at INTEGER NOT NULL,
    cleared_at INTEGER,                       -- when it ended
    PRIMARY KEY (target_id, rule)
) WITHOUT ROWID;

-- +goose Down
DROP TABLE typesense_alerts;
DROP TABLE typesense_samples;
DROP TABLE typesense_targets;
