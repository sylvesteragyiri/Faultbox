-- +goose Up
-- The Alerts page charts 30 days of deliveries by channel, trigger and
-- status, and lists the issues that alerted most. This index answers both
-- without reading the payloads, and replaces the one on created_at alone.
CREATE INDEX idx_notification_history_activity ON notification_history (created_at DESC, channel_id, trigger, status, issue_id);
DROP INDEX idx_notification_history_created;
-- The history's status filter, newest first.
CREATE INDEX idx_notification_history_status ON notification_history (status, created_at DESC);

-- +goose Down
DROP INDEX idx_notification_history_status;
CREATE INDEX idx_notification_history_created ON notification_history (created_at DESC);
DROP INDEX idx_notification_history_activity;
