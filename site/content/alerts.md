# Alerts

Faultbox can email you or call a webhook when something goes wrong. Only admins can manage alerts.

## Add a channel

Open **Alerts** and choose an email or webhook channel. Each channel has its own project, environments and triggers, so you can send production problems to your phone and staging ones to a shared inbox.

Choose **Save and send test** to check that it works.

To pause a channel, use its **On** switch on the Alerts page. It keeps its settings and history.

> **Set `FAULTBOX_PUBLIC_URL`** on the server, or the links in your alerts won't point to the right address.

## Email

| Send with | Use it when |
|---|---|
| **Resend** | You have a Resend account and a verified domain. It uses HTTPS, so it works where SMTP is blocked |
| **SMTP** | You have your own mail server, or a provider that offers SMTP. Port 587 with STARTTLS suits most |

Many cloud hosts block SMTP ports. If the test times out, use Resend.

## What to be alerted about

### Issues

- A new issue is found
- A resolved issue happens again
- A queued job fails for good
- One issue reaches a number of events within a time you choose

### Failing services

For the hosts your app [calls](outgoing.md):

- The share of failed calls reaches a percentage you choose
- The p95 duration goes over a limit you choose

Hosts are checked every 5 minutes. Set a minimum number of calls, so that one failed call at night doesn't wake you.

### Octane

- A request runs past its limit
- Every worker is busy two minutes in a row
- A worker's memory keeps climbing
- The crashes in one hour reach a number you choose

### Queues

For the jobs [waiting in your queues](queues.md#jobs-that-are-waiting):

- The oldest job has waited a number of minutes you choose
- The number of waiting jobs reaches a limit you choose

A queue has to be over the limit in two reports in a row, so a short burst doesn't alert. You also get a message when the queue has recovered. If its reports stop, you get neither: Faultbox can't know.

For the [workers](queues.md#running-workers) of your queues:

- A queue that had a worker has had none for a number of minutes you choose

This is about the queue, not about single workers, so restarts, deployments and long jobs don't alert. You get a message when a worker is back. Queues whose workers stop when there is nothing to do (`--stop-when-empty`) never alert.

All three are off on channels you made before they were added.

### Redis memory

Set these on each [Redis server](redis.md#memory-alerts). They go to every channel that's on.

### PostgreSQL

When a server can't be checked, runs out of connections, or has a stuck or blocked query. Set these on each [PostgreSQL server](postgres.md#alerts). They go to every channel that's on.

### Typesense

When a server can't be checked, is unhealthy, runs out of memory or disk, or gets slow. Set these on each [Typesense server](typesense.md#alerts). They go to every channel that's on.

## Avoid too many alerts

After an alert, the same issue and trigger stay quiet on that channel for the **cooldown** you set. A burst of 1,000 errors sends one alert. Ignored issues never alert.

## When delivery fails

Faultbox tries again after 30 seconds, 2 minutes, 10 minutes, 30 minutes and 2 hours, then marks the alert as failed. The Alerts page keeps a history, shows the reason and lets you retry. Its charts cover the last 30 days: what was delivered, why alerts fired, and which issues raised the most.

## Webhooks

Faultbox sends a JSON `POST` and expects any 2xx answer within 10 seconds. It doesn't follow redirects.

```json
{
  "delivery_id": 128,
  "trigger": "new_issue",
  "title": "App\\Exceptions\\PaymentFailed",
  "subject": "[Faultbox] New issue in Shop (production): App\\Exceptions\\PaymentFailed",
  "channel": "Ops webhook",
  "project": {"id": 1, "name": "Shop"},
  "environment": "production",
  "issue": {
    "id": 42,
    "title": "App\\Exceptions\\PaymentFailed",
    "category": "exception",
    "exception_type": "App\\Exceptions\\PaymentFailed",
    "message": "Card declined",
    "status": "unresolved",
    "occurrence_count": 1,
    "first_seen_at": "2026-12-24T10:14:03Z",
    "last_seen_at": "2026-12-24T10:14:03Z",
    "url": "https://errors.example.com/issues/42"
  },
  "sent_at": "2026-12-24T10:14:05Z"
}
```

For issues, `trigger` is `new_issue`, `regression`, `queue_failure` or `threshold`. A test sends `test`.

### Check the signature

Each channel has a signing secret, shown once when you create it. Use it to check that a request really came from your Faultbox:

| Header | Contents |
|---|---|
| `X-Faultbox-Signature` | `sha256=` and the HMAC-SHA256 of the timestamp, a dot and the raw body |
| `X-Faultbox-Timestamp` | When it was sent, in Unix seconds |
| `X-Faultbox-Event` | The trigger |
| `X-Faultbox-Delivery` | An ID that stays the same when a delivery is retried |

In Laravel:

```php
$timestamp = (string) $request->header('X-Faultbox-Timestamp');
$expected = 'sha256=' . hash_hmac('sha256', $timestamp . '.' . $request->getContent(), $secret);

abort_unless(
    hash_equals($expected, (string) $request->header('X-Faultbox-Signature'))
        && abs(time() - (int) $timestamp) < 300,
    401,
);
```
