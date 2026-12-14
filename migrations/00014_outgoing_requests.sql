-- Outgoing requests: the calls the monitored apps make to other services,
-- per host. Totals, never a row per call: the SDK adds calls up per host and
-- 5-minute period and sends them in telemetry batches (POST
-- /api/v1/telemetry), deduplicated by batch ID. Slow and failed calls are
-- also kept as samples, up to a daily cap per host. Never query strings,
-- headers, bodies or error messages.
--
-- Retention: the 5-minute totals and slow samples are short-lived (48 hours
-- by default); daily totals and failed samples follow issue retention.

-- +goose Up
CREATE TABLE app_outgoing_counts (
    period            INTEGER NOT NULL,            -- start of the 5 minutes, in ms
    project_id        INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment       TEXT    NOT NULL,
    host              TEXT    NOT NULL,            -- "(other)" past 200 hosts per project a day
    calls             INTEGER NOT NULL DEFAULT 0,
    ok                INTEGER NOT NULL DEFAULT 0,  -- 1xx to 3xx
    client_error      INTEGER NOT NULL DEFAULT 0,  -- 4xx except 429
    rate_limited      INTEGER NOT NULL DEFAULT 0,  -- 429
    server_error      INTEGER NOT NULL DEFAULT 0,  -- 5xx
    timed_out         INTEGER NOT NULL DEFAULT 0,
    connection_failed INTEGER NOT NULL DEFAULT 0,
    total_ms          INTEGER NOT NULL DEFAULT 0,
    max_ms            INTEGER NOT NULL DEFAULT 0,
    d0 INTEGER NOT NULL DEFAULT 0, d1 INTEGER NOT NULL DEFAULT 0, d2 INTEGER NOT NULL DEFAULT 0, d3 INTEGER NOT NULL DEFAULT 0,
    d4 INTEGER NOT NULL DEFAULT 0, d5 INTEGER NOT NULL DEFAULT 0, d6 INTEGER NOT NULL DEFAULT 0, d7 INTEGER NOT NULL DEFAULT 0,
    d8 INTEGER NOT NULL DEFAULT 0, d9 INTEGER NOT NULL DEFAULT 0, d10 INTEGER NOT NULL DEFAULT 0, d11 INTEGER NOT NULL DEFAULT 0,
    d12 INTEGER NOT NULL DEFAULT 0, d13 INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (period, project_id, environment, host)
) WITHOUT ROWID;

CREATE INDEX idx_app_outgoing_counts_project ON app_outgoing_counts (project_id, period);

-- d0..d13 count calls per duration bucket, as in queue_job_daily_counts
-- (bounds in store/jobruns.go).
CREATE TABLE app_outgoing_daily_counts (
    day               INTEGER NOT NULL,            -- days since the Unix epoch, UTC
    project_id        INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment       TEXT    NOT NULL,
    host              TEXT    NOT NULL,
    calls             INTEGER NOT NULL DEFAULT 0,
    ok                INTEGER NOT NULL DEFAULT 0,  -- 1xx to 3xx
    client_error      INTEGER NOT NULL DEFAULT 0,  -- 4xx except 429
    rate_limited      INTEGER NOT NULL DEFAULT 0,  -- 429
    server_error      INTEGER NOT NULL DEFAULT 0,  -- 5xx
    timed_out         INTEGER NOT NULL DEFAULT 0,
    connection_failed INTEGER NOT NULL DEFAULT 0,
    total_ms          INTEGER NOT NULL DEFAULT 0,
    max_ms            INTEGER NOT NULL DEFAULT 0,
    d0 INTEGER NOT NULL DEFAULT 0, d1 INTEGER NOT NULL DEFAULT 0, d2 INTEGER NOT NULL DEFAULT 0, d3 INTEGER NOT NULL DEFAULT 0,
    d4 INTEGER NOT NULL DEFAULT 0, d5 INTEGER NOT NULL DEFAULT 0, d6 INTEGER NOT NULL DEFAULT 0, d7 INTEGER NOT NULL DEFAULT 0,
    d8 INTEGER NOT NULL DEFAULT 0, d9 INTEGER NOT NULL DEFAULT 0, d10 INTEGER NOT NULL DEFAULT 0, d11 INTEGER NOT NULL DEFAULT 0,
    d12 INTEGER NOT NULL DEFAULT 0, d13 INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day, project_id, environment, host)
) WITHOUT ROWID;

CREATE INDEX idx_app_outgoing_daily_counts_project ON app_outgoing_daily_counts (project_id, day);

CREATE TABLE app_outgoing_samples (
    id             INTEGER PRIMARY KEY,
    project_id     INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment    TEXT    NOT NULL,
    release        TEXT,
    method         TEXT    NOT NULL,
    host           TEXT    NOT NULL,
    path           TEXT    NOT NULL,               -- a pattern: /v1/customers/*
    status         INTEGER,                        -- NULL when the host didn't answer
    outcome        TEXT    NOT NULL CHECK (outcome IN ('ok', 'client_error', 'rate_limited', 'server_error', 'timed_out', 'connection_failed')),
    failed         INTEGER NOT NULL,               -- server_error, timed_out or connection_failed; otherwise it was slow
    duration_ms    INTEGER NOT NULL,
    correlation_id TEXT,
    occurred_at    INTEGER NOT NULL
);

-- Recent samples, newest first, and the daily cap per host and kind.
CREATE INDEX idx_app_outgoing_samples_project ON app_outgoing_samples (project_id, occurred_at);
CREATE INDEX idx_app_outgoing_samples_host ON app_outgoing_samples (project_id, host, failed, occurred_at);
-- The sweep, which deletes slow and failed samples on different schedules.
CREATE INDEX idx_app_outgoing_samples_failed ON app_outgoing_samples (failed, occurred_at);

-- +goose Down
DROP TABLE app_outgoing_samples;
DROP TABLE app_outgoing_daily_counts;
DROP TABLE app_outgoing_counts;
