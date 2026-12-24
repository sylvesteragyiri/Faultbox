# Queues and jobs

Faultbox records every job your workers run, and gives failed jobs a page of their own. You don't need to change your jobs.

## Every job attempt

The **Jobs** page charts runs, duration and queue wait per day, and lists every job class and queue. Select a column heading to sort by it, and again to reverse the order. Select a job, or **Attempts**, to see recent attempts. Each attempt counts as one run:

| Result | Meaning |
|---|---|
| Succeeded | The job finished |
| Released | It threw or was released, and will run again |
| Failed | It won't run again |
| Timed out | It ran past its timeout |

Queued notifications, mailables, listeners and broadcasts are listed under their own class name.

**Queue wait** is the time from dispatch to start, so a rising wait means you need more workers. A delayed job's wait includes its delay.

Attempts are sent once a minute, every 500 runs, and when the worker stops. Jobs on the `sync` queue aren't counted here, because they run inside a request.

Jobs dispatched by the scheduler are listed here like any other. Whether they were dispatched on time is under [Scheduled tasks](schedule.md).

## Failed jobs

Choose **Failed jobs** on the Jobs page. Each failure has its exception, attempts, queue and connection, and links to its issue.

| Kind | What happened | Reported |
|---|---|---|
| Terminal | The job used up its attempts | Always |
| Manual | The job called `$this->fail()` | Always |
| Attempt | The job threw and will be retried | Only with `FAULTBOX_QUEUE_REPORT_ATTEMPTS=true` |

A failing job appears once, as a failed job, and not again as an ordinary exception. If you want both, set `FAULTBOX_QUEUE_REPORT_JOB_EXCEPTIONS=true`.

Faultbox doesn't retry jobs. Use `php artisan queue:retry` or Horizon.

## Link to Horizon

Open the project's page and set **Queue dashboard link** to your Horizon address. Failed jobs then link straight to it.

## Busy queues

Successful runs are kept for 48 hours and take about 100 MB of disk for each job a second. To use less, lower the [short-lived retention](data.md#how-long-data-is-kept) or set `FAULTBOX_JOB_RUNS_ENABLED=false` in your app. Failed jobs are still reported.
