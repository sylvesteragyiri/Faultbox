# Laravel settings

These go in your **Laravel app's** `.env`. Only the DSN and the API key are required.

After a change, run `php artisan config:clear` and restart your queue workers and Octane.

## Connection

| Setting | Default | What it does |
|---|---|---|
| `FAULTBOX_DSN` | None | Address of your Faultbox server |
| `FAULTBOX_API_KEY` | None | The project's key |
| `FAULTBOX_ENABLED` | `true` | `false` turns everything off |
| `FAULTBOX_ENVIRONMENT` | `APP_ENV` | Environment name |
| `FAULTBOX_RELEASE` | None | Version, tag or commit |
| `FAULTBOX_SEND_USER_ID` | `true` | Sends the logged-in user's ID |
| `FAULTBOX_HEADERS` | None | [Extra headers](#extra-headers) to send to Faultbox |

### Extra headers

Use these when something in front of Faultbox, such as [Cloudflare Access](cloudflare.md#a-service-token) or a proxy with a password, asks for its own credentials:

```ini
FAULTBOX_HEADERS="CF-Access-Client-Id: abc.access, CF-Access-Client-Secret: xyz"
```

- Keep the quotes, and separate headers with commas.
- You can send your own `Authorization` header, for example for basic auth. The API key then goes in `X-Faultbox-Key`. Update the Faultbox server first, because older ones don't accept both together.
- `php artisan faultbox:test` tells you if a header can't be used.

## What to report

| Setting | Default | What it does |
|---|---|---|
| `FAULTBOX_REQUESTS_ENABLED` | `true` | [Requests](requests.md) per route |
| `FAULTBOX_REQUESTS_SLOW_MS` | `1000` | Slower requests are kept as examples |
| `FAULTBOX_REQUESTS_SAMPLE_RATE` | `0.01` | Share of other requests kept as examples |
| `FAULTBOX_QUERIES_ENABLED` | `true` | [Database queries](queries.md) |
| `FAULTBOX_QUERIES_SLOW_MS` | `100` | Slower queries are kept as examples |
| `FAULTBOX_QUERIES_REPEATED_AFTER` | `10` | Runs in one request or job that count as repeated |
| `FAULTBOX_OUTGOING_ENABLED` | `true` | [Outgoing calls](outgoing.md) per host |
| `FAULTBOX_OUTGOING_SLOW_MS` | `1000` | Slower calls are kept as examples |
| `FAULTBOX_BREAKDOWN_ENABLED` | `true` | [Where the time went](requests.md#where-the-time-went), for examples and job runs |
| `FAULTBOX_CACHE_ENABLED` | `true` | [Cache](cache.md) totals |
| `FAULTBOX_COMMANDS_ENABLED` | `true` | [Artisan commands](activity.md#commands) |
| `FAULTBOX_SCHEDULE_ENABLED` | `true` | [Scheduled tasks](schedule.md) |
| `FAULTBOX_NOTIFICATIONS_ENABLED` | `true` | [Notifications](activity.md#notifications) |
| `FAULTBOX_MAIL_ENABLED` | `true` | [Mail](activity.md#mail) |

## Queues

| Setting | Default | What it does |
|---|---|---|
| `FAULTBOX_QUEUE_ENABLED` | `true` | Failed jobs, job runs, queue sizes and running workers |
| `FAULTBOX_JOB_RUNS_ENABLED` | `true` | Every job attempt, including successful ones |
| `FAULTBOX_JOB_RUNS_INTERVAL` | `60` | Seconds between sending job runs |
| `FAULTBOX_JOB_RUNS_SLOW_MS` | `1000` | Slower job runs say [where their time went](queues.md#where-a-jobs-time-went) |
| `FAULTBOX_QUEUE_SIZES_ENABLED` | `true` | How many jobs are [waiting](queues.md#jobs-that-are-waiting) in each queue |
| `FAULTBOX_QUEUE_SIZES_QUEUES` | None | Queues to report besides the ones your workers listen to, separated by commas |
| `FAULTBOX_QUEUE_SIZES_STORE` | Your default cache store | Cache store shared by the workers and the scheduler |
| `FAULTBOX_QUEUE_WORKERS_ENABLED` | `true` | Which [workers are running](queues.md#running-workers) |
| `FAULTBOX_QUEUE_REPORT_ATTEMPTS` | `false` | Also reports failures that will be retried |
| `FAULTBOX_QUEUE_REPORT_JOB_EXCEPTIONS` | `false` | Also reports a job's exception as an ordinary one |

## Octane

See [Laravel Octane](octane.md).

| Setting | Default | What it does |
|---|---|---|
| `FAULTBOX_OCTANE_ENABLED` | `true` | Watches FrankenPHP workers |
| `FAULTBOX_OCTANE_STORE` | None | Cache store shared by the workers and the scheduler |
| `FAULTBOX_OCTANE_PATH` | Temp directory | Where worker status files go when there's no store |
| `FAULTBOX_OCTANE_STUCK_AFTER` | `30` | Seconds before a request counts as stuck |

## Delivery and safety

The defaults keep a Faultbox outage from slowing your app down.

| Setting | Default | What it does |
|---|---|---|
| `FAULTBOX_TIMEOUT` | `2.0` | Seconds for a whole delivery |
| `FAULTBOX_CONNECT_TIMEOUT` | `1.0` | Seconds to connect |
| `FAULTBOX_RETRIES` | `1` | Extra tries when Faultbox is busy. Never after a timeout |
| `FAULTBOX_FLUSH_BUDGET` | `3.0` | Most seconds one request, job or command spends sending |
| `FAULTBOX_BREAKER_COOLDOWN` | `60` | Seconds to pause after a failure. `0` turns the pause off |
| `FAULTBOX_BREAKER_STORE` | `auto` | Where the pause is remembered: `auto`, `apcu`, `file` or `memory` |

## Publish the config file

Some options are only in the config file. To get your own copy:

```bash
php artisan vendor:publish --tag=faultbox-config
```

In `config/faultbox.php` you can also change:

| Option | What it does |
|---|---|
| `requests.ignore` | Routes that aren't counted |
| `queries.ignore` | Queries that aren't counted |
| `outgoing.ignore`, `outgoing.group` | Hosts to leave out, or to count as one |
| `cache.ignore` | Cache keys that aren't counted |
| `commands.ignore` | Commands that aren't reported |
| `schedule.ignore` | Scheduled tasks that aren't reported |
| `octane.thresholds` | Time limits for single routes |
| `ignore_exceptions` | Exception classes never to send |
| `headers` | Extra headers for Faultbox, as an array instead of `FAULTBOX_HEADERS` |
| `request_headers` | The request headers that are sent |
| `sanitize_pattern` | Which keys have their values removed |
| `max_events_per_request` | Most events from one request, 50 by default |
