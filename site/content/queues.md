# Queues and jobs

Faultbox records every job your workers run, and gives failed jobs a page of their own. You don't need to change your jobs.

## Every job attempt

The **Jobs** page charts runs, duration and queue wait per day. If a queue has no worker, or your app stops reporting, a notice says so above the charts.

Below the charts are four tabs: **Jobs**, **Attempts**, **Queues** and **Queue workers**. Switching tabs changes only the table; the charts stay as they are. The first tab lists every job class and queue. Select a column heading to sort by it, and again to reverse the order. Select a job, or **Attempts**, to see recent attempts. Each attempt counts as one run:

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

## Where a job's time went

On the **Attempts** tab, some runs have a **Where the time went** link. It opens the same page as for [an example request](requests.md#where-the-time-went): the run's queries, its calls to other services, the lines of code that made them, and what is left for the job's own code.

Failed, timed-out and retried runs have one, and so do successful runs over 1 second (`FAULTBOX_JOB_RUNS_SLOW_MS`). To save space, at most 20 successful and 20 other runs of each job keep it a day.

## Jobs that are waiting

A job only counts as a run once a worker picks it up. To show what is still waiting, your app reports the size of every queue once a minute. The **Queues** tab lists them, the longest wait first:

| Column | Meaning |
|---|---|
| Waiting | Jobs that are ready to run, waiting for a worker |
| Oldest wait | How long the oldest of them has been ready. A delay you set, or the pause before a retry, isn't counted |
| Delayed | Jobs that aren't due yet, retries included |
| Workers | How many workers listen to the queue, or **None** |

A wait that keeps growing means that no worker is running for that queue, or that there are too few. The [running workers](#running-workers) tell which. Set an [alert](alerts.md#queues) to hear about it.

### Set it up

You need **Laravel's scheduler**: the package schedules `faultbox:flush` to report every minute. See [how to run it](octane.md#set-it-up).

Faultbox asks about the default queue of your default connection, and about every queue your workers listen to. Workers note theirs in your app's cache, and the scheduler reads them there.

> **Do your workers and scheduler run in different containers?** Then both need a cache store that they share, such as `redis` or `database`. With the `file` store, list your queues instead.

To list queues yourself, separate them with commas. Put the connection in front when it isn't the default one:

```ini
FAULTBOX_QUEUE_SIZES_QUEUES=default,webhooks,redis-long:long
```

### What each queue driver can tell

| Driver | Waiting | Oldest wait |
|---|---|---|
| Redis, database | Yes | Yes |
| SQS | Yes, roughly | No. Set an alert on the number of waiting jobs |
| Beanstalkd | Yes | No |

This needs Laravel 12.19 or later. Before that, Redis queues still work, but other drivers only tell how many jobs they hold in all.

Up to 50 queues are reported by one app, and 100 are kept per project.

## Running workers

The **Queue workers** tab lists each worker that is running, with its queues, the job it's busy with and for how long, its memory and how long it has been up. It works for `queue:work` and Horizon, with any queue driver.

> **These aren't Octane's workers.** A queue worker is a `queue:work` or Horizon process that runs jobs in the background. An Octane worker answers web requests, and is on the [Octane](octane.md) page. They are separate processes, so adding one kind doesn't help the other.

You don't need to set anything up. Restart your workers after you update the package, and they report by themselves: when they start and stop, about once a minute in between, and before a job that may take long.

- **A long job isn't a missing worker.** A worker can't report while it runs a job, so it counts as busy until the job's timeout has passed. Without a timeout, that's a day.
- **A worker that was killed** disappears after 3 minutes without a report, or once the timeout of its job has passed. When its container restarts, the new worker replaces it at once.
- **Workers that ended badly** stay on the list for an hour, with the reason: out of memory, a job that timed out, a lost connection, a crash, or **Went silent** for one that said nothing. Those that stopped normally, such as after `--max-time` or a deployment, aren't listed.
- **In maintenance mode** workers take no jobs and don't report, unless they run with `--force`. They count as gone until the app is back up.

`queue:listen` and `queue:work --once` aren't listed. Up to 200 workers and 100 of their queues are kept per project.

Only the class of the current job is sent, never its contents. To turn this off, set `FAULTBOX_QUEUE_WORKERS_ENABLED=false` in your app, and turn off the alert for queues without a worker.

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
