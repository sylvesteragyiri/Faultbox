# Introduction

Faultbox is a self-hosted error and queue monitor for Laravel. It collects exceptions, failed jobs and performance data from your apps, groups them, and alerts you when something needs attention.

It's one small Go program with a SQLite database. There's no separate database server, Redis or Node.js to run, and it's designed to fit in **128 MB of memory and half a CPU core**.

It was built by a contract developer who ran out of free monitoring events within days. [Why Faultbox exists](about.md) tells the story.

## What you get

| Page | What it shows |
|---|---|
| [Issues](issues.md) | Exceptions, failed jobs and failed notifications, with repeats grouped into one issue |
| [Requests](requests.md) | Traffic, errors and response times for each route |
| [Queries](queries.md) | Slow database queries, and ones repeated in a loop (N+1) |
| [Jobs](queues.md) | Every queue job attempt, how long it ran and waited, and every failed job |
| [Scheduled tasks](schedule.md) | What the scheduler ran, what failed, and what should have run but didn't |
| [Outgoing](outgoing.md) | Calls your app makes to other services: failures, timeouts and speed |
| [Octane](octane.md) | Stuck requests, busy workers, memory leaks and crashes on FrankenPHP |
| [Commands, Notifications and Mail](activity.md) | What ran or was sent, and what failed |
| [Cache](cache.md) | Hit rate per store and key pattern |
| [Redis](redis.md) | Memory use of your Redis servers |
| [PostgreSQL](postgres.md) | Connections, stuck queries and size of your PostgreSQL servers |
| [Typesense](typesense.md) | Memory, disk and search speed of your Typesense servers |
| [Alerts](alerts.md) | Email and signed webhooks |

One Faultbox can watch several Laravel apps, each as its own project with its own API key.

## Requirements

**For the Faultbox server**

- Docker with Compose, on an `amd64` or `arm64` machine
- 128 MB of memory and half a CPU core
- Disk space for the data you keep. See [How much disk it needs](data.md#how-much-disk-it-needs)

**For each Laravel app**

- Laravel 12 or 13
- PHP 8.2 or later, with the `curl` extension recommended
- A network route from the app to Faultbox

## Your data stays with you

Everything is stored in one SQLite file on your server. Faultbox sends nothing to anyone, except the alerts you set up and the login check if you turn on [Cloudflare Turnstile](deployment.md#protect-the-login-page).

The Laravel package sends as little as it can: route patterns instead of URLs, key patterns instead of cache keys, and never passwords, tokens or email content. [What is sent](how-it-works.md#what-is-sent-and-what-isnt) has the details.

## Next steps

1. [Install the server](installation.md)
2. [Connect your Laravel app](connect-laravel.md)
3. [Set up an alert](alerts.md)
4. [Secure it](security.md) before you use it for real
