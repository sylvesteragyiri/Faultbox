-- Octane runtime health: the workers of Laravel Octane apps, what kept them
-- busy, their memory and how they ended. The SDK's faultbox:flush sends one
-- report a minute per app (POST /api/v1/telemetry, "octane"), so the cost
-- follows the number of workers, never the traffic.
--
-- Retention: workers, their memory samples and the last state of each host
-- are short-lived (48 hours by default); requests and hourly counts follow
-- issue retention.

-- +goose Up
CREATE TABLE octane_workers (
    id          INTEGER PRIMARY KEY,
    project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment TEXT    NOT NULL,
    host        TEXT    NOT NULL,             -- "(other)" past 100 hosts per project a day
    uuid        TEXT    NOT NULL,             -- a new one each time a worker starts
    state       TEXT    NOT NULL CHECK (state IN ('idle', 'busy', 'stopped', 'crashed')),
    reason      TEXT,                         -- why it crashed
    started_at  INTEGER NOT NULL,
    active_at   INTEGER NOT NULL,             -- its last request, or its end
    reported_at INTEGER NOT NULL,             -- when Faultbox last heard about it
    requests    INTEGER NOT NULL,
    streams     INTEGER NOT NULL,
    memory      INTEGER NOT NULL,             -- bytes, after its last request
    leak        INTEGER NOT NULL DEFAULT 0,   -- bytes gained per 1,000 requests; 0 when memory is steady
    UNIQUE (project_id, uuid)
);
CREATE INDEX idx_octane_workers_project ON octane_workers (project_id, reported_at);
CREATE INDEX idx_octane_workers_reported ON octane_workers (reported_at);
CREATE INDEX idx_octane_workers_crashed ON octane_workers (active_at) WHERE state = 'crashed';

CREATE TABLE octane_samples (
    worker_id  INTEGER NOT NULL REFERENCES octane_workers (id) ON DELETE CASCADE,
    sampled_at INTEGER NOT NULL,
    memory     INTEGER NOT NULL,
    requests   INTEGER NOT NULL,              -- served by then, for the trend
    PRIMARY KEY (worker_id, sampled_at)
) WITHOUT ROWID;
CREATE INDEX idx_octane_samples_sampled ON octane_samples (sampled_at);

-- Requests that ran past their threshold, or that a worker crashed in.
CREATE TABLE octane_requests (
    id          INTEGER PRIMARY KEY,
    project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment TEXT    NOT NULL,
    host        TEXT    NOT NULL,
    uuid        TEXT    NOT NULL,
    worker_uuid TEXT    NOT NULL,             -- outlives the worker's row
    method      TEXT    NOT NULL,
    route       TEXT    NOT NULL,             -- a pattern: /orders/{order}
    user_id     TEXT,
    stream      INTEGER NOT NULL,
    stuck       INTEGER NOT NULL,             -- it ran past its threshold
    ended       TEXT    NOT NULL CHECK (ended IN ('running', 'completed', 'client_gone', 'lifetime', 'error', 'crashed')),
    started_at  INTEGER NOT NULL,
    duration_ms INTEGER NOT NULL,             -- so far, while it runs
    reported_at INTEGER NOT NULL,
    UNIQUE (project_id, uuid)
);
CREATE INDEX idx_octane_requests_project ON octane_requests (project_id, started_at);
CREATE INDEX idx_octane_requests_started ON octane_requests (started_at);
CREATE INDEX idx_octane_requests_reported ON octane_requests (reported_at);

-- The latest count of busy workers per host.
CREATE TABLE octane_hosts (
    project_id      INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment     TEXT    NOT NULL,
    host            TEXT    NOT NULL,
    reported_at     INTEGER NOT NULL,
    busy            INTEGER NOT NULL,
    total           INTEGER NOT NULL,
    saturated_since INTEGER,                  -- since when every report found all workers busy
    PRIMARY KEY (project_id, environment, host)
) WITHOUT ROWID;
CREATE INDEX idx_octane_hosts_reported ON octane_hosts (reported_at);

CREATE TABLE octane_hourly_counts (
    hour        INTEGER NOT NULL,             -- start of the hour, in ms
    project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment TEXT    NOT NULL,
    host        TEXT    NOT NULL,
    max_busy    INTEGER NOT NULL DEFAULT 0,
    max_workers INTEGER NOT NULL DEFAULT 0,
    saturated   INTEGER NOT NULL DEFAULT 0,   -- reports, one a minute, that found every worker busy
    starts      INTEGER NOT NULL DEFAULT 0,
    stops       INTEGER NOT NULL DEFAULT 0,   -- clean ones, such as after --max-requests
    crashes     INTEGER NOT NULL DEFAULT 0,
    stuck       INTEGER NOT NULL DEFAULT 0,
    abandoned   INTEGER NOT NULL DEFAULT 0,   -- stuck streams whose client had gone
    max_memory  INTEGER NOT NULL DEFAULT 0,   -- bytes, of one worker
    PRIMARY KEY (hour, project_id, environment, host)
) WITHOUT ROWID;
CREATE INDEX idx_octane_hourly_counts_project ON octane_hourly_counts (project_id, hour);

-- What a channel alerts about. Off on existing channels.
ALTER TABLE notification_channels ADD COLUMN octane_stuck INTEGER NOT NULL DEFAULT 0;
ALTER TABLE notification_channels ADD COLUMN octane_saturated INTEGER NOT NULL DEFAULT 0;
ALTER TABLE notification_channels ADD COLUMN octane_leak INTEGER NOT NULL DEFAULT 0;
ALTER TABLE notification_channels ADD COLUMN octane_crashes INTEGER NOT NULL DEFAULT 0; -- in an hour; 0 = off

-- What each channel was last alerted about, as in outgoing_alerts.
CREATE TABLE octane_alerts (
    channel_id  INTEGER NOT NULL REFERENCES notification_channels (id) ON DELETE CASCADE,
    project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment TEXT    NOT NULL,
    rule        TEXT    NOT NULL CHECK (rule IN ('stuck', 'saturated', 'leak', 'crashes')),
    subject     TEXT    NOT NULL,             -- the route or host, "" for crashes
    active      INTEGER NOT NULL,             -- 1 until it's over
    alerted_at  INTEGER NOT NULL,             -- for the channel's cooldown
    PRIMARY KEY (channel_id, project_id, environment, rule, subject)
) WITHOUT ROWID;
CREATE INDEX idx_octane_alerts_project ON octane_alerts (project_id);

-- +goose Down
DROP TABLE octane_alerts;
ALTER TABLE notification_channels DROP COLUMN octane_crashes;
ALTER TABLE notification_channels DROP COLUMN octane_leak;
ALTER TABLE notification_channels DROP COLUMN octane_saturated;
ALTER TABLE notification_channels DROP COLUMN octane_stuck;
DROP TABLE octane_hourly_counts;
DROP TABLE octane_hosts;
DROP TABLE octane_requests;
DROP TABLE octane_samples;
DROP TABLE octane_workers;
