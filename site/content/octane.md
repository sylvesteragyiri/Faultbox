# Laravel Octane

Faultbox works with Octane without any setup: context, user and correlation ID are reset for every request. On **FrankenPHP**, it also watches the workers themselves.

## Worker health

The **Octane** page shows problems that can take an app down without an exception:

| Problem | What it means |
|---|---|
| Stuck requests | A request has been running for over 30 seconds |
| Streams that hold a worker | The browser has gone, but the stream is still running |
| Every worker is busy | New requests have to wait |
| Rising memory | A worker uses more memory with every request |
| Crashes | A worker stopped unexpectedly, and the request it was serving |

Charts at the top show busy workers, stuck requests and crashes, and the most memory one worker used, for the last 24 hours up to 30 days. Steps in which every worker of a host was busy stand out.

Below them are the workers running now, busy ones first; select a column heading to sort by it. The last list has the stuck and crashed requests.

The workers that run your queue jobs are a different kind, listed under [Jobs → Queue workers](queues.md#running-workers).

RoadRunner and Swoole aren't supported on this page. Everything else in Faultbox works with them.

## Set it up

1. Run Octane on **FrankenPHP**.
2. Run **Laravel's scheduler**. A stuck worker can't report on itself, so the package schedules `faultbox:flush` to do it every minute.

   ```bash
   # A cron entry on the server
   * * * * * cd /path/to/your/app && php artisan schedule:run >> /dev/null 2>&1

   # Or a process that keeps running
   php artisan schedule:work
   ```

3. Reload the workers after you install or update the package:

   ```bash
   php artisan octane:reload
   ```

### Octane and the scheduler in different containers

By default, workers leave their status in files in the temp directory. A scheduler in another container can't see them, so the page says **No workers are reporting**.

Name a cache store that both containers can reach:

```ini
FAULTBOX_OCTANE_STORE=redis
```

Set it for **both** containers and recreate them. Do the same if your app runs on several servers.

### Check it

Open a few pages of your app, then run this where your scheduler runs:

```bash
php artisan faultbox:flush
```

It should say how many workers it reported. [Troubleshooting](troubleshooting.md#the-octane-page-says-no-workers-are-reporting) explains the other answers.

## Requests that are meant to run long

[Publish the config file](laravel-settings.md#publish-the-config-file) and set a limit in seconds by route name or address. Use `0` for no limit:

```php
'octane' => [
    // ...
    'stuck_after' => 30,
    'thresholds' => ['reports.*' => 120, 'api/events' => 0],
],
```

## Event streams that end by themselves

PHP only notices that a browser has gone when it writes to it, so a silent stream can hold a worker for good. `Faultbox::stream()` sends heartbeats, stops when the browser leaves, and ends after its lifetime:

```php
use Faultbox\Laravel\Facades\Faultbox;

return Faultbox::stream(fn () => $feed->next(), lifetime: 120);
```

Return the next message as a string or an array, `null` when there's none yet, or `false` to end the stream. The browser's `EventSource` reconnects by itself.
