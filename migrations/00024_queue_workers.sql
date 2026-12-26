-- The apps' running queue workers, and the queues that have or had one. Each
-- worker reports about itself once a minute, when it starts and stops, and
-- before a job that may run long (POST /api/v1/telemetry, "queue_workers").
--
-- Retention: a worker goes with the short-lived data (48 hours by default)
-- after it was last known to run, a queue a week after its last worker.

-- +goose Up
CREATE TABLE app_queue_workers (
    id             INTEGER PRIMARY KEY,       -- at most 200 per project; the longest gone make room
    project_id     INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    uuid           TEXT    NOT NULL,          -- made up by the worker when it starts
    environment    TEXT    NOT NULL,
    host           TEXT    NOT NULL,
    pid            INTEGER NOT NULL,          -- 0 when unknown
    connection     TEXT    NOT NULL,
    queues         TEXT    NOT NULL,          -- comma-separated, by priority
    state          TEXT    NOT NULL CHECK (state IN ('idle', 'busy', 'stopped')),
    reason         TEXT    NOT NULL DEFAULT '', -- why it stopped, when Laravel tells
    job            TEXT    NOT NULL DEFAULT '',
    job_started_at INTEGER,
    memory         INTEGER NOT NULL,
    jobs           INTEGER NOT NULL,          -- finished since it started
    started_at     INTEGER NOT NULL,
    active_at      INTEGER NOT NULL,          -- when it reported, by its own clock
    reported_at    INTEGER NOT NULL,          -- the same by Faultbox's clock
    expires_at     INTEGER NOT NULL,          -- until when silence is normal; past once it's gone
    UNIQUE (project_id, uuid)
);
CREATE INDEX idx_app_queue_workers_expires ON app_queue_workers (expires_at);

CREATE TABLE app_worker_queues (
    id          INTEGER PRIMARY KEY,          -- at most 100 per project
    project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment TEXT    NOT NULL,
    connection  TEXT    NOT NULL,
    queue       TEXT    NOT NULL,
    seen_at     INTEGER NOT NULL,             -- the last report of any of its workers
    on_demand   INTEGER NOT NULL,             -- 1 when that worker stops as soon as the queue is empty
    UNIQUE (project_id, environment, connection, queue)
);
CREATE INDEX idx_app_worker_queues_seen ON app_worker_queues (seen_at);

-- Alert when a queue has had no worker for this long; 0 = off, as on existing channels.
ALTER TABLE notification_channels ADD COLUMN queue_no_worker_minutes INTEGER NOT NULL DEFAULT 0;

-- What each channel was last alerted about, as in queue_alerts.
CREATE TABLE worker_alerts (
    channel_id INTEGER NOT NULL REFERENCES notification_channels (id) ON DELETE CASCADE,
    queue_id   INTEGER NOT NULL REFERENCES app_worker_queues (id) ON DELETE CASCADE,
    active     INTEGER NOT NULL,              -- 1 until a worker is back
    alerted_at INTEGER NOT NULL,              -- for the channel's cooldown
    PRIMARY KEY (channel_id, queue_id)
) WITHOUT ROWID;
CREATE INDEX idx_worker_alerts_queue ON worker_alerts (queue_id);

-- +goose Down
DROP TABLE worker_alerts;
ALTER TABLE notification_channels DROP COLUMN queue_no_worker_minutes;
DROP TABLE app_worker_queues;
DROP TABLE app_queue_workers;
