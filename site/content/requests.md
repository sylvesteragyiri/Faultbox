# Requests

The **Requests** page shows which routes are busy, slow or failing. Every request your app answers is counted.

## What it shows

- **Requests by status:** 1xx to 3xx, 4xx and 5xx over time.
- **Duration:** the average and the p95.
- **A table of routes**, which you can search. Select a column heading to sort by it, and again to reverse the order.
- **A page per route**, with example requests. An example links to an issue when the same request raised one.

Requests are listed under their route pattern, such as `/bookings/{id}`. The ones that match no route are counted together as `(not found)`, so bots trying random addresses don't fill the list.

> **The route table covers whole days.** Routes are totalled per day, so with a range of 1 or 24 hours the table includes everything since the start of the first day. The charts use the exact range.

## Which requests are kept as examples

- Failed ones, with a 5xx status
- Slow ones, over 1 second
- 1% of the rest

At most 20 examples per route are kept a day.

## When they appear

Totals are sent about once a minute, after a response, by whichever request finds that a minute has passed. On a quiet site, the last totals wait for the next request.

## Settings

| Setting | Default | What it does |
|---|---|---|
| `FAULTBOX_REQUESTS_ENABLED` | `true` | Counts requests |
| `FAULTBOX_REQUESTS_SLOW_MS` | `1000` | Keeps slower requests as examples |
| `FAULTBOX_REQUESTS_SAMPLE_RATE` | `0.01` | Share of the other requests kept as examples, from 0 to 1 |

`OPTIONS` requests and Laravel's `/up` health check aren't counted. To leave out more, [publish the config file](laravel-settings.md#publish-the-config-file) and list routes by address or name:

```php
'requests' => [
    // ...
    'ignore' => ['/up', 'horizon/*', 'telescope*'],
],
```
