-- What an example request or a job run spent its time on: its queries, its
-- calls to other services and the slowest of each, with the lines that made
-- them (POST /api/v1/telemetry, "breakdown"). It is read as a whole and never
-- searched, so it is kept as JSON on the row it describes and goes with it.
--
-- The indexes only hold rows with a breakdown. They find the request or run a
-- slow query or call was part of, and count a day's runs with one.

-- +goose Up
ALTER TABLE app_request_samples ADD COLUMN breakdown TEXT;
ALTER TABLE queue_job_runs ADD COLUMN breakdown TEXT;
ALTER TABLE app_outgoing_samples ADD COLUMN origin TEXT;

CREATE INDEX idx_app_request_samples_breakdown ON app_request_samples (correlation_id) WHERE breakdown IS NOT NULL;
CREATE INDEX idx_queue_job_runs_breakdown ON queue_job_runs (uuid) WHERE breakdown IS NOT NULL;
CREATE INDEX idx_queue_job_runs_breakdown_day ON queue_job_runs (project_id, finished_at, job_name, outcome) WHERE breakdown IS NOT NULL;

-- +goose Down
DROP INDEX idx_queue_job_runs_breakdown_day;
DROP INDEX idx_queue_job_runs_breakdown;
DROP INDEX idx_app_request_samples_breakdown;
ALTER TABLE app_outgoing_samples DROP COLUMN origin;
ALTER TABLE queue_job_runs DROP COLUMN breakdown;
ALTER TABLE app_request_samples DROP COLUMN breakdown;
