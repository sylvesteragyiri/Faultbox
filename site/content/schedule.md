# Scheduled tasks

Faultbox records everything Laravel's scheduler runs, and tells you when a task that should have run didn't. You don't need to change your schedule.

The **Scheduled tasks** page covers commands, jobs, closures and shell commands. At the top it shows which tasks are late or due next, and charts of runs and duration.

Below that is a table with each task's schedule, runs, failures, skips, duration and next due time. Late tasks come first, then the ones failing most. Select a column heading to sort by it, or a task to see its runs.

| Result | Meaning |
|---|---|
| Succeeded | It finished with exit code 0 |
| Failed | It threw, or ended with another exit code |
| Skipped | It was due, but a condition such as `when()`, a paused scheduler or a run that was still going stopped it |

## Late and missed tasks

A task is **late** when nothing was heard of it 5 minutes after it was due, plus the time of its longest recent run. A task that has never run gets an hour.

When the task is heard of again, it shows **Missed** with the time it didn't run, so a night without backups is still visible in the morning. If every task is late, the page says so: the scheduler itself has probably stopped. Check that `schedule:run` is started every minute, or that `schedule:work` is running.

Late tasks are shown on the page. They don't send an [alert](alerts.md) yet. A failed task does become an [issue](issues.md), which can.

## Scheduled jobs are on two pages

`Schedule::job()` only puts a job on the queue. **Scheduled tasks** shows whether it was put there on time, and [Jobs](queues.md) shows how it ran. A scheduled command is also listed under [Commands](activity.md#commands). The **job** or **command** label beside a task opens its other page.

## Name your closures

A closure has no name, so it's shown by its description, or else by its file and line:

```php
Schedule::call(fn () => Invitation::expired()->delete())
    ->daily()
    ->description('Delete expired invitations');
```

## What is sent

The command, class or program name, the description, the cron expression and how each run went. A command's arguments are never sent.

The schedule itself is sent when it changes, and every hour. Tasks you remove from it disappear from the page within a few hours, or once their last runs are out of range.

To leave tasks out, add their names to `schedule.ignore` in the [config file](laravel-settings.md#publish-the-config-file). To turn this off, set `FAULTBOX_SCHEDULE_ENABLED=false`.
