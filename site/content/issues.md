# Issues

An issue is one problem in your app, however many times it happened. Exceptions, failed jobs and failed notifications all become issues.

## Find an issue

The **Issues** page starts with what's active, newest activity first. Use the tabs to switch between exceptions, failed jobs and notifications, and the filters to narrow the list by status, release, exception type or when it was last seen.

The project and environment selector at the top of the sidebar applies to every page.

## Read an issue

Opening an issue shows:

- **The stack trace**, with your own code open and framework code folded away.
- **How often it happens:** the total, the last 30 and 7 days, and which environments and releases it affects.
- **The releases it was first and last seen in**, if you set `FAULTBOX_RELEASE`.
- **The request, user and context** of a single event. Use **Newer** and **Older** to step through events.
- **The correlation ID**, which ties together everything from the same request.

## Work on it

| Action | What it does |
|---|---|
| **Resolve** | Marks it fixed. If it happens again, it reopens and can [alert you](alerts.md) |
| **Ignore** | Keeps counting, but stays out of the list and never alerts |
| **Reopen** | Makes it active again |
| **Assign to me** | Shows others that you're on it |

Tick several issues to change them all at once.

## Old events

Single events are deleted after 30 days, unless you change the [retention](data.md#how-long-data-is-kept). The issue itself stays, with its counts, dates and one example stack trace.

## Report something yourself

You can send handled exceptions and messages, and add your own context. See [Manual reporting](reporting.md).
