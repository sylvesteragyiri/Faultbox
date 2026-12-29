# Troubleshooting

Start with these two. They find most problems:

```bash
php artisan faultbox:test          # in your Laravel app
docker compose logs --tail 50      # where Faultbox runs
```

## The server doesn't start

| The log says | What to do |
|---|---|
| `FAULTBOX_SECRET must be set and at least 32 bytes` | Set it in `.env`. Generate one with `openssl rand -base64 48` |
| `FAULTBOX_ADMIN_PASSWORD must be at least 12 characters` | Use a longer password |
| `set both FAULTBOX_ADMIN_EMAIL and FAULTBOX_ADMIN_PASSWORD, or neither` | One of them is missing |
| Something about a migration | Restore your backup, or keep the log and ask for help |

## The page doesn't open

| Problem | What to do |
|---|---|
| It opens on the server, but not from another computer | That's the default. Choose [how to open it](security.md#keep-it-off-the-public-internet) |
| It stopped working after you replaced `compose.yaml` | The new file closes the port to other machines: see [Get the current compose.yaml](data.md#get-the-current-composeyaml) |
| The tunnel's address shows an error | Look at `docker compose logs cloudflared`, and check that the service URL is `http://faultbox:8080` |

## I can't log in

- The email and password in `.env` only create the **first** user. Changing them later does nothing.
- Reset the password on the [command line](users.md#someone-cant-log-in).
- After too many failed tries, wait 15 minutes.

## The test event doesn't arrive

| Problem | What to do |
|---|---|
| Faultbox can't be reached | Check `FAULTBOX_DSN`. In Docker, `localhost` is the container itself: see [Which address to use](connect-laravel.md#which-address-to-use) |
| Faultbox is behind Cloudflare Access | Access blocks the package. [Give your app another way in](cloudflare.md#5-let-your-laravel-apps-report) |
| Something in front of Faultbox refused the request, or it answered with a redirect | Check that `FAULTBOX_DSN` starts with `https`, and that [`FAULTBOX_HEADERS`](laravel-settings.md#extra-headers) holds what your proxy or Cloudflare Access expects. A service token may have expired |
| The key is rejected | Copy the key again, or regenerate it on the project's page |
| The project is disabled | Enable it on the project's page |
| The environment isn't accepted | Add it to the project, or change `FAULTBOX_ENVIRONMENT` |
| It still uses the old settings | Run `php artisan config:clear`, or `config:cache` if you cache the config |

## The test works, but real errors don't appear

- Queue workers and Octane still run the old code. [Restart them](connect-laravel.md#5-restart-long-running-processes).
- The exception may be in Laravel's `dontReport` list.
- Your code may catch it without calling `report($e)`.
- After an outage, sending pauses for up to 60 seconds.

## Requests, cache or outgoing calls are missing

- Totals arrive about a minute later, with the next request.
- Check that the matching setting isn't `false`, for example `FAULTBOX_REQUESTS_ENABLED`.
- PHP must be able to write to the system temp directory, where the totals are collected.
- Outgoing calls are only counted when they use [Laravel's HTTP client](outgoing.md#which-calls-are-counted).

## The Octane page says no workers are reporting

Run `php artisan faultbox:flush` in the container or on the server **where your scheduler runs**:

| It says | What to do |
|---|---|
| `Reported 8 Octane workers.` | Reporting works. If the page goes quiet again, the scheduler isn't running every minute |
| `No Octane workers have started yet.` | The scheduler can't see the workers. If they're in different containers, set [`FAULTBOX_OCTANE_STORE`](octane.md#octane-and-the-scheduler-in-different-containers). Otherwise reload Octane and open a page |
| `Octane monitoring is off.` | Octane isn't installed, or `FAULTBOX_OCTANE_ENABLED` is `false` |

## Queue sizes are missing or have stopped

Run `php artisan faultbox:flush` in the container or on the server **where your scheduler runs**:

| It says | What to do |
|---|---|
| `Reported 3 queues.` | Reporting works. If the page goes quiet again, the scheduler isn't running every minute |
| `No queue could be asked for its size.` | Your default connection is `sync`, or the scheduler can't reach your queue server. Check its queue settings |
| `Queue sizes are off.` | `FAULTBOX_QUEUE_SIZES_ENABLED` or `FAULTBOX_QUEUE_ENABLED` is `false` |

If only some queues are listed, the scheduler can't see which ones your workers listen to. Use a [cache store they share, or list the queues](queues.md#set-it-up).

## A queue shows no worker, but one is running

- The worker still runs the old package. [Restart it](connect-laravel.md#5-restart-long-running-processes) after an update.
- It runs `queue:listen` or `queue:work --once`, which [aren't listed](queues.md#running-workers).
- The app is in maintenance mode, so the worker takes no jobs.
- It can't reach Faultbox. Run `php artisan faultbox:test` in the worker's container.

## Alerts don't arrive

- Send a test from the channel's page. The delivery history shows the error.
- Check that the channel is on, and that its project and environments match.
- If SMTP times out, your host may block it. Use Resend.
- An ignored issue never alerts, and a repeated one waits for the cooldown.

## The server answers 429 or 503

- **429** means one project sends more than 50 events a second. Look for a loop that keeps throwing.
- **503** means the queue is full or the server is restarting. If it happens often, give Faultbox more CPU or a faster disk.
