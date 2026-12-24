# How it works

Faultbox has two parts: a package inside your Laravel app that reports what happens, and a server that stores, groups and shows it.

## The path of an error

<ol class="flow">
<li><strong>Your app throws an exception.</strong> The package picks it up from Laravel's exception handler, so your <code>dontReport</code> rules still apply.</li>
<li><strong>The package cleans it.</strong> Passwords, tokens and similar values are removed before anything leaves your app.</li>
<li><strong>It's sent after the response.</strong> Your user already has their page by then.</li>
<li><strong>The server puts it in a queue</strong> and answers straight away.</li>
<li><strong>A background writer cleans it a second time</strong>, groups it into an issue, and stores it with others in one batch.</li>
<li><strong>Alerts go out</strong> if the issue matches one of your channels.</li>
</ol>

## How errors are grouped

Events with the same fingerprint become one issue. The fingerprint is made from:

1. The exception class.
2. The message, with changing parts removed. `Order 42 not found` and `Order 97 not found` are the same issue.
3. The top five stack frames in your own code, without line numbers. Editing nearby code doesn't split an issue.

For a failed job, the job class counts too, so the same exception in two different jobs makes two issues.

## Totals instead of rows

An app can handle thousands of requests and cache reads a minute. Storing each one would need a much bigger server, so the package adds them up first and sends the totals about once a minute.

| Data | What is stored |
|---|---|
| Exceptions and failed jobs | Every one |
| Notifications and mail | Daily totals, and every failure |
| Artisan commands, scheduled tasks and job attempts | Every run |
| Requests | Totals per route, and a few examples |
| Database queries | Totals per query, and a few slow or repeated examples |
| Outgoing calls | Totals per host, and a few slow or failed examples |
| Cache | Totals per key pattern |

That's why durations marked **p95** are approximate: they come from counts in time ranges, not from every single value. A p95 of 300 ms means that 95% took about 300 ms or less.

## What is sent, and what isn't

| Sent | Never sent |
|---|---|
| Exception class, message and stack trace | Values under keys such as `password`, `token` and `secret` |
| The logged-in user's ID | Names, email addresses or other user details, unless you add them |
| A short list of request headers | `Authorization` and `Cookie` headers |
| Job class, queue and timings | The serialized job |
| Mail and notification class names | Recipients, subjects or content |
| Database queries with every value replaced by `?` | Values and bindings |
| Cache key patterns such as `users:*:profile` | Cache values |
| Command names | Command arguments |

**Request addresses:** the Requests page gets only route patterns, such as `/orders/{id}`. An exception also includes the full address of the request it happened in, with sensitive query values removed.

**Exception messages** are sent as your code wrote them, so avoid putting personal data in them.

To send no user ID, set `FAULTBOX_SEND_USER_ID=false`.

## What happens when Faultbox is down

Your app keeps working. The package is built so that monitoring can't become the outage:

- **Time limits:** connecting may take 1 second and a whole delivery 2 seconds.
- **Circuit breaker:** after a failure, the package stops sending for 60 seconds. An outage costs one short timeout a minute, not one for every error.
- **Time budget:** one request, job or command never spends more than 3 seconds sending.
- **No exceptions of its own:** every hook is guarded, so a bug in the package can't break your code.

Events from the pause are dropped, not saved for later. You can change these limits in [Laravel settings](laravel-settings.md#delivery-and-safety).

## What happens when the server is busy

The queue holds up to 1,000 events. If it fills up, the server answers `503`, and the package tries once more before giving up. Each project may send 50 events a second, with bursts of 200, so one app with a runaway loop can't crowd out the others.
