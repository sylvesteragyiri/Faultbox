-- Outgoing requests, part three: faster Outgoing pages.
--
-- The 24-hour range read a day of 5-minute totals, 288 rows per host, which
-- took seconds with many hosts on half a CPU core. It now reads hourly totals,
-- written next to the other two. They are short-lived, like the 5-minute
-- totals.

-- +goose Up
CREATE TABLE app_outgoing_hourly_counts (
    hour              INTEGER NOT NULL,            -- start of the hour, in ms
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
    PRIMARY KEY (hour, project_id, environment, host)
) WITHOUT ROWID;

CREATE INDEX idx_app_outgoing_hourly_counts_project ON app_outgoing_hourly_counts (project_id, hour);

-- One host's page reads only that host's rows, not every host's.
CREATE INDEX idx_app_outgoing_hourly_counts_host ON app_outgoing_hourly_counts (host, hour);
CREATE INDEX idx_app_outgoing_daily_counts_host ON app_outgoing_daily_counts (host, day);

-- The hours the 5-minute totals still cover.
INSERT INTO app_outgoing_hourly_counts (hour, project_id, environment, host,
    calls, ok, client_error, rate_limited, server_error, timed_out, connection_failed, total_ms, max_ms,
    d0, d1, d2, d3, d4, d5, d6, d7, d8, d9, d10, d11, d12, d13)
SELECT period - period % 3600000, project_id, environment, host,
    SUM(calls), SUM(ok), SUM(client_error), SUM(rate_limited), SUM(server_error), SUM(timed_out), SUM(connection_failed),
    SUM(total_ms), MAX(max_ms),
    SUM(d0), SUM(d1), SUM(d2), SUM(d3), SUM(d4), SUM(d5), SUM(d6), SUM(d7), SUM(d8), SUM(d9), SUM(d10), SUM(d11), SUM(d12), SUM(d13)
FROM app_outgoing_counts
GROUP BY period - period % 3600000, project_id, environment, host;

-- +goose Down
DROP INDEX idx_app_outgoing_daily_counts_host;
DROP TABLE app_outgoing_hourly_counts;
