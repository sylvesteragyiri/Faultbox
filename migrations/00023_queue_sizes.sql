-- How many jobs wait in the apps' queues, and for how long the oldest has.
-- The SDK's faultbox:flush reports once a minute per queue (POST
-- /api/v1/telemetry, "queue_sizes"), so the cost follows the number of
-- queues, never the number of jobs.
--
-- Retention: both tables are short-lived (48 hours by default).

-- +goose Up
CREATE TABLE app_queues (
    id             INTEGER PRIMARY KEY,
    project_id     INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment    TEXT    NOT NULL,
    connection     TEXT    NOT NULL,
    queue          TEXT    NOT NULL,          -- at most 100 per project; more aren't stored
    sampled_at     INTEGER NOT NULL,          -- when the app asked, by its own clock
    reported_at    INTEGER NOT NULL,          -- when Faultbox last heard about it
    pending        INTEGER NOT NULL,          -- ready to run, waiting for a worker
    delayed        INTEGER,                   -- not due yet; NULL when the app can't tell
    reserved       INTEGER,                   -- being worked on
    oldest_wait_ms INTEGER,                   -- NULL when nothing waits, or the driver can't tell
    UNIQUE (project_id, environment, connection, queue)
);
CREATE INDEX idx_app_queues_reported ON app_queues (reported_at);

CREATE TABLE app_queue_samples (
    queue_id       INTEGER NOT NULL REFERENCES app_queues (id) ON DELETE CASCADE,
    minute         INTEGER NOT NULL,          -- start of the minute, in ms
    pending        INTEGER NOT NULL,
    oldest_wait_ms INTEGER,
    PRIMARY KEY (queue_id, minute)
) WITHOUT ROWID;
CREATE INDEX idx_app_queue_samples_minute ON app_queue_samples (minute);

-- What a channel alerts about; 0 = off, as on existing channels.
ALTER TABLE notification_channels ADD COLUMN queue_wait_minutes INTEGER NOT NULL DEFAULT 0;
ALTER TABLE notification_channels ADD COLUMN queue_waiting_jobs INTEGER NOT NULL DEFAULT 0;

-- What each channel was last alerted about, as in octane_alerts.
CREATE TABLE queue_alerts (
    channel_id INTEGER NOT NULL REFERENCES notification_channels (id) ON DELETE CASCADE,
    queue_id   INTEGER NOT NULL REFERENCES app_queues (id) ON DELETE CASCADE,
    rule       TEXT    NOT NULL CHECK (rule IN ('wait', 'size')),
    active     INTEGER NOT NULL,              -- 1 until it recovers
    alerted_at INTEGER NOT NULL,              -- for the channel's cooldown
    PRIMARY KEY (channel_id, queue_id, rule)
) WITHOUT ROWID;
CREATE INDEX idx_queue_alerts_queue ON queue_alerts (queue_id);

-- +goose Down
DROP TABLE queue_alerts;
ALTER TABLE notification_channels DROP COLUMN queue_waiting_jobs;
ALTER TABLE notification_channels DROP COLUMN queue_wait_minutes;
DROP TABLE app_queue_samples;
DROP TABLE app_queues;
