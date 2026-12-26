# Queries

The **Queries** page shows which database queries take the most time, and which requests and jobs run too many. Queries that differ only in their values are counted as one.

## What it shows

- **Queries over time**, with the share that took over 100 ms.
- **Duration:** the average and the p95.
- **Every query:** its connection, number of calls, total time, average and p95. Select a column heading to sort by it, and again to reverse the order.
- **Requests and jobs:** how many queries each route, job and command runs, and how long they take together.
- **A page per query**, with recent examples: what ran it and the file and line in your app. An example links to [the whole request](requests.md#where-the-time-went) or job run it was part of, if that one was kept, and to an issue when the same request raised one.

To see one database only, choose it from the connection menu at the top. The menu also shows how much time each connection took. The filter doesn't apply to **Requests and jobs**, which are counted across all connections.

> **The tables cover whole days.** Queries are totalled per day, so with a range of 1 or 24 hours the tables include everything since the start of the first day. The charts use the exact range.

## Finding N+1 queries

An N+1 is a query that runs once for every row of a list, often because a relation is loaded inside a loop:

```php
foreach (Order::all() as $order) {
    echo $order->customer->name; // one query per order
}
```

A `select` that runs 10 times or more in one request, job or command gets an **N+1?** mark with the most times it ran in one. To find them all, select **N+1 only**. Loading the relation up front replaces them with one query:

```php
Order::with('customer')->get();
```

Reading a table in chunks doesn't count as repeated. The mark is a hint: some loops are fine as they are.

## Your data stays in your app

The package replaces every value with `?` before anything is sent, and never reads the bindings:

```sql
select * from `users` where `email` = ? limit ?
```

Table and column names are sent. Queries in a form the package doesn't recognize, such as MongoDB commands, are counted as `(other)`.

## What is counted

Queries that run in a request, a queue job or an artisan command. A queue worker looking for its next job isn't counted, and neither are closures run by the scheduler. A job on the `sync` queue, or a command called from your code, is part of what called it.

Requests and commands that you [leave out](laravel-settings.md#publish-the-config-file) are left out here too, and so are the tables of Laravel Telescope and Pulse.

## Limits

Up to 1,000 different queries per project are counted by name each day. The rest are counted together as `(other)`. At most 5 slow and 5 repeated examples per query are kept a day.

## When they appear

Totals are sent about once a minute, after a response or a job. On a quiet site, the last totals wait for the next one.

## Settings

| Setting | Default | What it does |
|---|---|---|
| `FAULTBOX_QUERIES_ENABLED` | `true` | Counts database queries |
| `FAULTBOX_QUERIES_SLOW_MS` | `100` | Keeps slower queries as examples |
| `FAULTBOX_QUERIES_REPEATED_AFTER` | `10` | How many times one request, job or command may run a query before it counts as repeated |

To leave out queries, [publish the config file](laravel-settings.md#publish-the-config-file) and list patterns; `*` is a wildcard:

```php
'queries' => [
    // ...
    'ignore' => ['*[`"]telescope_*', '*[`"]pulse_*', '*`audit_log`*'],
],
```
