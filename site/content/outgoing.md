# Outgoing requests

The **Outgoing** page shows the calls your app makes to other services, such as a payment provider or an SMS gateway. It answers the question "is it us, or is it them?"

## What it shows

At the top, for the last hour up to 30 days: how calls ended, the share that failed, and how long they took.

Below that, a table of hosts: calls, 4xx and 429 answers, timeouts, failures, failure rate, p95 and the slowest call. The hosts with the most failures come first; select a column heading to sort by it. Open a host to see its slow and failed calls, with the file and line in your app that made them. A call links to [the whole request](requests.md#where-the-time-went) or job run it was part of, if that one was kept.

A call counts as **failed** when the host answers with a 5xx, doesn't answer in time, or can't be reached. A 4xx is an answer, so it isn't a failure.

Each attempt is one call. With `Http::retry(3)`, a call that fails three times counts as three.

## Which calls are counted

Calls made with **Laravel's HTTP client**, such as `Http::get()` and `Http::pool()`.

Calls made with Guzzle directly aren't counted, and neither are SDKs that bring their own client.

## Alerts

An [alert channel](alerts.md#failing-services) can tell you when a host fails too often or becomes slow.

## Leave out or combine hosts

[Publish the config file](laravel-settings.md#publish-the-config-file), then:

```php
'outgoing' => [
    // ...
    'ignore' => ['localhost:2019'],
    'group' => ['*.myshopify.com'],
],
```

- `ignore` leaves hosts out. With Octane on FrankenPHP, `localhost:2019` is Octane talking to its own server.
- `group` counts matching hosts as one. Use it when every customer has their own host.

Calls over 1 second are kept as slow examples. Change that with `FAULTBOX_OUTGOING_SLOW_MS`.
