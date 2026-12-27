# Requests

The **Requests** page shows which routes are busy, slow or failing. Every request your app answers is counted.

## What it shows

- **Requests by status:** 1xx to 3xx, 4xx and 5xx over time.
- **Duration:** the average and the p95.
- **A table of routes**, which you can search. Select a column heading to sort by it, and again to reverse the order.
- **A page per route**, with example requests. Select one to see [where its time went](#where-the-time-went).

Requests are listed under their route pattern, such as `/bookings/{id}`. The ones that match no route are counted together as `(not found)`, so bots trying random addresses don't fill the list.

> **The route table covers whole days.** Routes are totalled per day, so with a range of 1 or 24 hours the table includes everything since the start of the first day. The charts use the exact range.

## Which requests are kept as examples

- Failed ones, with a 5xx status
- Slow ones, over 1 second
- 1% of the rest

At most 20 examples per route are kept a day.

## Where the time went

Open an example to see what that one request spent its time on:

- **Database:** how many queries it ran and how long they took together.
- **Calls to other services:** the same, for calls made with Laravel's HTTP client. Calls made at the same time count once.
- **The app's own code:** what is left. It also holds cache, Redis, files and Laravel itself.

A timeline from 0 to the total time shows each step as a block, as long as the step took. Each block starts where the one before it ended, so together they fill the whole time. They are in the order they first ran. Repeats are one block, and the app's own code, which really runs between the steps, comes last. An older version of the app's Faultbox package doesn't send when each step started: then the slowest queries come first, and the page says so.

The slowest five queries and calls are listed with how often they ran and the file and line in your app that made them. A query's line is shown when it took 5 ms or more. The page also names the controller, and links to an issue when the same request raised one.

You can also get there from the examples on a [query's](queries.md) or a [host's](outgoing.md) page. Slow, failed and retried [job runs](queues.md#where-a-jobs-time-went) have the same page.

> **"No breakdown for this request"** usually means that the app's Faultbox package is too old. Update it, and new examples will have one.

Database queries and calls are only known if they're [monitored](laravel-settings.md#what-to-report). If one of them is off, the page says so.

## When they appear

Totals are sent about once a minute, after a response, by whichever request finds that a minute has passed. On a quiet site, the last totals wait for the next request.

## Settings

| Setting | Default | What it does |
|---|---|---|
| `FAULTBOX_REQUESTS_ENABLED` | `true` | Counts requests |
| `FAULTBOX_REQUESTS_SLOW_MS` | `1000` | Keeps slower requests as examples |
| `FAULTBOX_REQUESTS_SAMPLE_RATE` | `0.01` | Share of the other requests kept as examples, from 0 to 1 |
| `FAULTBOX_BREAKDOWN_ENABLED` | `true` | Sends where the time went, for examples and job runs |

`OPTIONS` requests and Laravel's `/up` health check aren't counted. To leave out more, [publish the config file](laravel-settings.md#publish-the-config-file) and list routes by address or name:

```php
'requests' => [
    // ...
    'ignore' => ['/up', 'horizon/*', 'telescope*'],
],
```
