-- Requests: the HTTP requests the monitored apps answer, per route (M10).
-- Totals, never a row per request: the SDK adds requests up per route and
-- hour, and per minute for the whole app, and sends them in telemetry batches
-- (POST /api/v1/telemetry), deduplicated by batch ID. Slow and failed
-- requests, and a small random share of the rest, are also kept as examples,
-- up to a daily cap. Only route patterns, never URLs, parameters, headers,
-- bodies or users.
--
-- d0..d13 count requests per duration bucket, as in queue_job_daily_counts
-- (bounds in store/jobruns.go).
--
-- Retention: totals per minute and slow and sampled examples are short-lived
-- (48 hours by default); daily totals and failed examples follow issue
-- retention.

-- +goose Up
CREATE TABLE app_request_daily_counts (
    day          INTEGER NOT NULL,            -- days since the Unix epoch, UTC
    project_id   INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment  TEXT    NOT NULL,
    route        TEXT    NOT NULL,            -- a pattern: /bookings/{id}; "(not found)", or "(other)" past 2,000 routes per project a day
    method       TEXT    NOT NULL,            -- '' for the two groups in brackets
    requests     INTEGER NOT NULL DEFAULT 0,
    ok           INTEGER NOT NULL DEFAULT 0,  -- 1xx to 3xx
    client_error INTEGER NOT NULL DEFAULT 0,  -- 4xx
    server_error INTEGER NOT NULL DEFAULT 0,  -- 5xx
    total_ms     INTEGER NOT NULL DEFAULT 0,
    max_ms       INTEGER NOT NULL DEFAULT 0,
    d0 INTEGER NOT NULL DEFAULT 0, d1 INTEGER NOT NULL DEFAULT 0, d2 INTEGER NOT NULL DEFAULT 0, d3 INTEGER NOT NULL DEFAULT 0,
    d4 INTEGER NOT NULL DEFAULT 0, d5 INTEGER NOT NULL DEFAULT 0, d6 INTEGER NOT NULL DEFAULT 0, d7 INTEGER NOT NULL DEFAULT 0,
    d8 INTEGER NOT NULL DEFAULT 0, d9 INTEGER NOT NULL DEFAULT 0, d10 INTEGER NOT NULL DEFAULT 0, d11 INTEGER NOT NULL DEFAULT 0,
    d12 INTEGER NOT NULL DEFAULT 0, d13 INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day, project_id, environment, route, method)
) WITHOUT ROWID;

CREATE INDEX idx_app_request_daily_counts_project ON app_request_daily_counts (project_id, day);
-- One route's page reads only that route's rows. Don't add counters to this
-- index: every batch would then rewrite a page of it per route.
CREATE INDEX idx_app_request_daily_counts_route ON app_request_daily_counts (route, method, day);

-- The whole app per minute, for the charts of the last hour and day.
CREATE TABLE app_request_minute_totals (
    minute       INTEGER NOT NULL,            -- start of the minute, in ms
    project_id   INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment  TEXT    NOT NULL,
    requests     INTEGER NOT NULL DEFAULT 0,
    ok           INTEGER NOT NULL DEFAULT 0,  -- 1xx to 3xx
    client_error INTEGER NOT NULL DEFAULT 0,  -- 4xx
    server_error INTEGER NOT NULL DEFAULT 0,  -- 5xx
    total_ms     INTEGER NOT NULL DEFAULT 0,
    max_ms       INTEGER NOT NULL DEFAULT 0,
    d0 INTEGER NOT NULL DEFAULT 0, d1 INTEGER NOT NULL DEFAULT 0, d2 INTEGER NOT NULL DEFAULT 0, d3 INTEGER NOT NULL DEFAULT 0,
    d4 INTEGER NOT NULL DEFAULT 0, d5 INTEGER NOT NULL DEFAULT 0, d6 INTEGER NOT NULL DEFAULT 0, d7 INTEGER NOT NULL DEFAULT 0,
    d8 INTEGER NOT NULL DEFAULT 0, d9 INTEGER NOT NULL DEFAULT 0, d10 INTEGER NOT NULL DEFAULT 0, d11 INTEGER NOT NULL DEFAULT 0,
    d12 INTEGER NOT NULL DEFAULT 0, d13 INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (minute, project_id, environment)
) WITHOUT ROWID;

CREATE INDEX idx_app_request_minute_totals_project ON app_request_minute_totals (project_id, minute);

-- The whole app per day, so long ranges never add up every route.
CREATE TABLE app_request_daily_totals (
    day          INTEGER NOT NULL,
    project_id   INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment  TEXT    NOT NULL,
    requests     INTEGER NOT NULL DEFAULT 0,
    ok           INTEGER NOT NULL DEFAULT 0,  -- 1xx to 3xx
    client_error INTEGER NOT NULL DEFAULT 0,  -- 4xx
    server_error INTEGER NOT NULL DEFAULT 0,  -- 5xx
    total_ms     INTEGER NOT NULL DEFAULT 0,
    max_ms       INTEGER NOT NULL DEFAULT 0,
    d0 INTEGER NOT NULL DEFAULT 0, d1 INTEGER NOT NULL DEFAULT 0, d2 INTEGER NOT NULL DEFAULT 0, d3 INTEGER NOT NULL DEFAULT 0,
    d4 INTEGER NOT NULL DEFAULT 0, d5 INTEGER NOT NULL DEFAULT 0, d6 INTEGER NOT NULL DEFAULT 0, d7 INTEGER NOT NULL DEFAULT 0,
    d8 INTEGER NOT NULL DEFAULT 0, d9 INTEGER NOT NULL DEFAULT 0, d10 INTEGER NOT NULL DEFAULT 0, d11 INTEGER NOT NULL DEFAULT 0,
    d12 INTEGER NOT NULL DEFAULT 0, d13 INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day, project_id, environment)
) WITHOUT ROWID;

CREATE INDEX idx_app_request_daily_totals_project ON app_request_daily_totals (project_id, day);

CREATE TABLE app_request_samples (
    id             INTEGER PRIMARY KEY,
    project_id     INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment    TEXT    NOT NULL,
    release        TEXT,
    method         TEXT    NOT NULL,
    route          TEXT    NOT NULL,
    status         INTEGER NOT NULL,
    kind           TEXT    NOT NULL CHECK (kind IN ('failed', 'slow', 'sampled')),
    duration_ms    INTEGER NOT NULL,
    correlation_id TEXT,
    occurred_at    INTEGER NOT NULL
);

-- One route's examples, newest first, and the daily cap per route.
CREATE INDEX idx_app_request_samples_route ON app_request_samples (route, method, occurred_at);
-- The daily cap per project.
CREATE INDEX idx_app_request_samples_project ON app_request_samples (project_id, kind, occurred_at);
-- The sweep, which deletes failed examples on a schedule of their own.
CREATE INDEX idx_app_request_samples_kind ON app_request_samples (kind, occurred_at);

-- +goose Down
DROP TABLE app_request_samples;
DROP TABLE app_request_daily_totals;
DROP TABLE app_request_minute_totals;
DROP TABLE app_request_daily_counts;
