-- M9 scheduled tasks: what is on the monitored apps' schedules, every run
-- and skip, and a daily rollup per task. All of it arrives in telemetry
-- batches (POST /api/v1/telemetry), deduplicated by batch ID.
--
-- Retention: successful and skipped runs are deleted after the short-lived
-- data period (48 hours by default); failed runs, the rollup and tasks not
-- heard of again after the issue retention period.

-- +goose Up
CREATE TABLE scheduled_tasks (
    id             INTEGER PRIMARY KEY,
    project_id     INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment    TEXT    NOT NULL,
    task_key       TEXT    NOT NULL,            -- a hash the SDK makes of what runs and when
    kind           TEXT    NOT NULL CHECK (kind IN ('command', 'job', 'call', 'exec')),
    name           TEXT    NOT NULL,            -- command, class or program; never arguments
    description    TEXT    NOT NULL DEFAULT '',
    expression     TEXT    NOT NULL,            -- cron
    repeat_seconds INTEGER NOT NULL DEFAULT 0,  -- for tasks that run more than once a minute
    timezone       TEXT    NOT NULL,
    next_due_at    INTEGER,                     -- worked out by the app; NULL when it never comes round
    missed_at      INTEGER,                     -- when it was last due and didn't run
    longest_ms     INTEGER NOT NULL DEFAULT 0,  -- fades, so one slow run doesn't count forever
    last_run_at    INTEGER,                     -- the last run's start, skips left out
    last_status    TEXT    NOT NULL DEFAULT '',
    listed_at      INTEGER NOT NULL DEFAULT 0,  -- when the app last sent it with its schedule
    seen_at        INTEGER NOT NULL,            -- when it was last heard of at all
    UNIQUE (project_id, environment, task_key)
);

CREATE INDEX idx_scheduled_tasks_seen ON scheduled_tasks (seen_at);

CREATE TABLE schedule_runs (
    id            INTEGER PRIMARY KEY,
    project_id    INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    task_id       INTEGER NOT NULL REFERENCES scheduled_tasks (id) ON DELETE CASCADE,
    uuid          TEXT    NOT NULL,
    environment   TEXT    NOT NULL,
    release       TEXT,
    status        TEXT    NOT NULL CHECK (status IN ('succeeded', 'failed', 'skipped')),
    skip_reason   TEXT    NOT NULL DEFAULT '',
    exit_code     INTEGER,
    duration_ms   INTEGER NOT NULL,
    error_type    TEXT,
    error_message TEXT,
    started_at    INTEGER NOT NULL
);

-- The runs list, newest first: everything, by project, by status, by task.
CREATE INDEX idx_schedule_runs_started ON schedule_runs (started_at);
CREATE INDEX idx_schedule_runs_project ON schedule_runs (project_id, started_at);
CREATE INDEX idx_schedule_runs_project_status ON schedule_runs (project_id, status, started_at);
CREATE INDEX idx_schedule_runs_task ON schedule_runs (task_id, started_at);
-- And the retention sweep, which deletes failures on a schedule of their own.
CREATE INDEX idx_schedule_runs_status ON schedule_runs (status, started_at);

-- Per day and task. d0..d13 count runs per duration bucket, as in
-- queue_job_daily_counts. Skips aren't runs.
CREATE TABLE schedule_daily_counts (
    day         INTEGER NOT NULL,               -- days since the Unix epoch, UTC
    task_id     INTEGER NOT NULL REFERENCES scheduled_tasks (id) ON DELETE CASCADE,
    project_id  INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment TEXT    NOT NULL,
    succeeded   INTEGER NOT NULL DEFAULT 0,
    failed      INTEGER NOT NULL DEFAULT 0,
    skipped     INTEGER NOT NULL DEFAULT 0,
    total_ms    INTEGER NOT NULL DEFAULT 0,
    max_ms      INTEGER NOT NULL DEFAULT 0,
    d0 INTEGER NOT NULL DEFAULT 0, d1 INTEGER NOT NULL DEFAULT 0, d2 INTEGER NOT NULL DEFAULT 0, d3 INTEGER NOT NULL DEFAULT 0,
    d4 INTEGER NOT NULL DEFAULT 0, d5 INTEGER NOT NULL DEFAULT 0, d6 INTEGER NOT NULL DEFAULT 0, d7 INTEGER NOT NULL DEFAULT 0,
    d8 INTEGER NOT NULL DEFAULT 0, d9 INTEGER NOT NULL DEFAULT 0, d10 INTEGER NOT NULL DEFAULT 0, d11 INTEGER NOT NULL DEFAULT 0,
    d12 INTEGER NOT NULL DEFAULT 0, d13 INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (day, task_id)
) WITHOUT ROWID;

CREATE INDEX idx_schedule_daily_counts_project ON schedule_daily_counts (project_id, day);
CREATE INDEX idx_schedule_daily_counts_task ON schedule_daily_counts (task_id);

-- +goose Down
DROP TABLE schedule_daily_counts;
DROP TABLE schedule_runs;
DROP TABLE scheduled_tasks;
