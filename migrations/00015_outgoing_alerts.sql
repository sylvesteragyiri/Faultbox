-- Outgoing requests, part two: the page that lists one host's slow and
-- failed calls, and alerts for a failing or slow host.

-- +goose Up

-- One host's samples, newest first, for one project or all of them. It
-- replaces an index no query uses: samples are always read per host.
CREATE INDEX idx_app_outgoing_samples_recent ON app_outgoing_samples (host, occurred_at);
DROP INDEX idx_app_outgoing_samples_project;

-- A channel can alert when a host's calls in 5 minutes fail too often or are
-- too slow. Both are off (0) until someone turns them on.
ALTER TABLE notification_channels ADD COLUMN outgoing_failure_percent INTEGER NOT NULL DEFAULT 0; -- 1 to 100
ALTER TABLE notification_channels ADD COLUMN outgoing_p95_ms INTEGER NOT NULL DEFAULT 0;          -- a bound of JobBucketBounds
ALTER TABLE notification_channels ADD COLUMN outgoing_min_calls INTEGER NOT NULL DEFAULT 20;      -- fewer calls say nothing

-- Which hosts each channel was last alerted about, so a host that stays over
-- its limit is one alert, also across restarts.
CREATE TABLE outgoing_alerts (
    channel_id  INTEGER NOT NULL REFERENCES notification_channels (id) ON DELETE CASCADE,
    project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment TEXT    NOT NULL,
    host        TEXT    NOT NULL,
    rule        TEXT    NOT NULL CHECK (rule IN ('failures', 'slow')),
    active      INTEGER NOT NULL,  -- 1 until the host recovers
    alerted_at  INTEGER NOT NULL,  -- for the channel's cooldown
    over_at     INTEGER NOT NULL,  -- the last time it was over the limit
    PRIMARY KEY (channel_id, project_id, environment, host, rule)
) WITHOUT ROWID;

CREATE INDEX idx_outgoing_alerts_project ON outgoing_alerts (project_id);

-- +goose Down
DROP TABLE outgoing_alerts;
ALTER TABLE notification_channels DROP COLUMN outgoing_min_calls;
ALTER TABLE notification_channels DROP COLUMN outgoing_p95_ms;
ALTER TABLE notification_channels DROP COLUMN outgoing_failure_percent;
CREATE INDEX idx_app_outgoing_samples_project ON app_outgoing_samples (project_id, occurred_at);
DROP INDEX idx_app_outgoing_samples_recent;
