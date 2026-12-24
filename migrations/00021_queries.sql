-- Queries: the database queries the monitored apps run, per shape (P4).
-- A shape is a statement with its values taken out:
-- "select * from users where id = ?". The SDK groups queries in the app and
-- sends totals in telemetry batches (POST /api/v1/telemetry), so the cost here
-- follows the number of shapes, never the traffic. Slow queries, and ones
-- repeated many times in one request or job (a possible N+1), are also kept
-- as examples, up to a daily cap. Never bindings.
--
-- Times are in microseconds, because most queries take less than a few
-- milliseconds. d0..d13 count queries per duration bucket, with bounds of
-- their own (QueryBucketBounds in store/queries.go).
--
-- Retention: totals per minute and examples are short-lived (48 hours by
-- default); daily totals follow issue retention, and a shape goes once
-- nothing has used it for that long.

-- +goose Up

-- The text is kept once per project, so the daily rows stay small.
CREATE TABLE app_query_shapes (
    id         INTEGER PRIMARY KEY,
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    hash       TEXT    NOT NULL,            -- of sql
    sql        TEXT    NOT NULL,            -- "(other)" past 1,000 shapes per project a day
    origin     TEXT,                        -- where the latest example came from: app/Models/User.php:42
    seen_at    INTEGER NOT NULL,            -- start of the latest day it ran, in ms
    UNIQUE (project_id, hash)
);

-- The shapes of a day, for the daily cap.
CREATE INDEX idx_app_query_shapes_project ON app_query_shapes (project_id, seen_at);
CREATE INDEX idx_app_query_shapes_seen ON app_query_shapes (seen_at);

CREATE TABLE app_query_daily_counts (
    day         INTEGER NOT NULL,            -- days since the Unix epoch, UTC
    project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment TEXT    NOT NULL,
    shape_id    INTEGER NOT NULL REFERENCES app_query_shapes (id) ON DELETE CASCADE,
    connection  TEXT    NOT NULL,
    queries     INTEGER NOT NULL DEFAULT 0,
    total_us    INTEGER NOT NULL DEFAULT 0,
    max_us      INTEGER NOT NULL DEFAULT 0,
    repeated    INTEGER NOT NULL DEFAULT 0,  -- requests, jobs and commands that ran it many times
    max_repeats INTEGER NOT NULL DEFAULT 0,  -- the most times one of those ran it
    d0 INTEGER NOT NULL DEFAULT 0, d1 INTEGER NOT NULL DEFAULT 0, d2 INTEGER NOT NULL DEFAULT 0, d3 INTEGER NOT NULL DEFAULT 0,
    d4 INTEGER NOT NULL DEFAULT 0, d5 INTEGER NOT NULL DEFAULT 0, d6 INTEGER NOT NULL DEFAULT 0, d7 INTEGER NOT NULL DEFAULT 0,
    d8 INTEGER NOT NULL DEFAULT 0, d9 INTEGER NOT NULL DEFAULT 0, d10 INTEGER NOT NULL DEFAULT 0, d11 INTEGER NOT NULL DEFAULT 0,
    d12 INTEGER NOT NULL DEFAULT 0, d13 INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day, project_id, environment, shape_id, connection)
) WITHOUT ROWID;

CREATE INDEX idx_app_query_daily_counts_project ON app_query_daily_counts (project_id, day);
-- One shape's page, and the shapes a table shows. No counters in it: every
-- batch would then rewrite a page of it per shape (see 00019).
CREATE INDEX idx_app_query_daily_counts_shape ON app_query_daily_counts (shape_id, day);

-- Every query per connection and minute, for the charts of the last hour and day.
CREATE TABLE app_query_minute_totals (
    minute      INTEGER NOT NULL,            -- start of the minute, in ms
    project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment TEXT    NOT NULL,
    connection  TEXT    NOT NULL,            -- "(other)" past 20 a day
    queries     INTEGER NOT NULL DEFAULT 0,
    total_us    INTEGER NOT NULL DEFAULT 0,
    max_us      INTEGER NOT NULL DEFAULT 0,
    d0 INTEGER NOT NULL DEFAULT 0, d1 INTEGER NOT NULL DEFAULT 0, d2 INTEGER NOT NULL DEFAULT 0, d3 INTEGER NOT NULL DEFAULT 0,
    d4 INTEGER NOT NULL DEFAULT 0, d5 INTEGER NOT NULL DEFAULT 0, d6 INTEGER NOT NULL DEFAULT 0, d7 INTEGER NOT NULL DEFAULT 0,
    d8 INTEGER NOT NULL DEFAULT 0, d9 INTEGER NOT NULL DEFAULT 0, d10 INTEGER NOT NULL DEFAULT 0, d11 INTEGER NOT NULL DEFAULT 0,
    d12 INTEGER NOT NULL DEFAULT 0, d13 INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (minute, project_id, environment, connection)
) WITHOUT ROWID;

CREATE INDEX idx_app_query_minute_totals_project ON app_query_minute_totals (project_id, minute);

-- The same per day, so long ranges never add up every shape.
CREATE TABLE app_query_daily_totals (
    day         INTEGER NOT NULL,
    project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment TEXT    NOT NULL,
    connection  TEXT    NOT NULL,
    queries     INTEGER NOT NULL DEFAULT 0,
    total_us    INTEGER NOT NULL DEFAULT 0,
    max_us      INTEGER NOT NULL DEFAULT 0,
    d0 INTEGER NOT NULL DEFAULT 0, d1 INTEGER NOT NULL DEFAULT 0, d2 INTEGER NOT NULL DEFAULT 0, d3 INTEGER NOT NULL DEFAULT 0,
    d4 INTEGER NOT NULL DEFAULT 0, d5 INTEGER NOT NULL DEFAULT 0, d6 INTEGER NOT NULL DEFAULT 0, d7 INTEGER NOT NULL DEFAULT 0,
    d8 INTEGER NOT NULL DEFAULT 0, d9 INTEGER NOT NULL DEFAULT 0, d10 INTEGER NOT NULL DEFAULT 0, d11 INTEGER NOT NULL DEFAULT 0,
    d12 INTEGER NOT NULL DEFAULT 0, d13 INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day, project_id, environment, connection)
) WITHOUT ROWID;

CREATE INDEX idx_app_query_daily_totals_project ON app_query_daily_totals (project_id, day);

-- What ran the queries: how many each request, job or command needs.
CREATE TABLE app_query_source_daily_counts (
    day         INTEGER NOT NULL,
    project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment TEXT    NOT NULL,
    kind        TEXT    NOT NULL,            -- request, job or command; '' for "(other)"
    name        TEXT    NOT NULL,            -- "GET /bookings/{id}", a job class or a command; "(other)" past 1,000 a day
    runs        INTEGER NOT NULL DEFAULT 0,  -- those that ran at least one query
    queries     INTEGER NOT NULL DEFAULT 0,
    total_us    INTEGER NOT NULL DEFAULT 0,  -- spent in the database
    max_queries INTEGER NOT NULL DEFAULT 0,  -- the most in one run
    PRIMARY KEY (day, project_id, environment, kind, name)
) WITHOUT ROWID;

CREATE INDEX idx_app_query_source_daily_counts_project ON app_query_source_daily_counts (project_id, day);

CREATE TABLE app_query_samples (
    id             INTEGER PRIMARY KEY,
    project_id     INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment    TEXT    NOT NULL,
    release        TEXT,
    shape_id       INTEGER NOT NULL REFERENCES app_query_shapes (id) ON DELETE CASCADE,
    connection     TEXT    NOT NULL,
    kind           TEXT    NOT NULL CHECK (kind IN ('slow', 'repeated')),
    duration_us    INTEGER NOT NULL,            -- of all its repeats together
    times          INTEGER NOT NULL,            -- 1 for a slow query
    origin         TEXT,
    source_kind    TEXT    NOT NULL,            -- as in app_query_source_daily_counts, or ''
    source         TEXT    NOT NULL,
    correlation_id TEXT,
    occurred_at    INTEGER NOT NULL
);

-- One shape's examples, newest first, and the daily cap per shape.
CREATE INDEX idx_app_query_samples_shape ON app_query_samples (shape_id, occurred_at);
-- The daily cap per project.
CREATE INDEX idx_app_query_samples_project ON app_query_samples (project_id, kind, occurred_at);
CREATE INDEX idx_app_query_samples_time ON app_query_samples (occurred_at);

-- +goose Down
DROP TABLE app_query_samples;
DROP TABLE app_query_source_daily_counts;
DROP TABLE app_query_daily_totals;
DROP TABLE app_query_minute_totals;
DROP TABLE app_query_daily_counts;
DROP TABLE app_query_shapes;
