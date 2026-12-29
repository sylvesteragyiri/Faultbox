-- PostgreSQL servers to monitor. The connection URL is sealed like a Redis
-- server's (redis_targets). Nothing connects to them yet; what the checks
-- find gets its own tables (docs/plans/postgres-monitoring.md).

-- +goose Up
CREATE TABLE postgres_targets (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    endpoint BLOB NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    alert_enabled INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    last_checked_at INTEGER,
    last_error TEXT NOT NULL DEFAULT ''
);

-- +goose Down
DROP TABLE postgres_targets;
