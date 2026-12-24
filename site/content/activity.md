# Commands, notifications and mail

These three pages show what your app did in the background, and what went wrong. All of it is reported automatically.

## Commands

Every artisan command run, with its exit code and duration, and the exception if it threw one. Commands started by the scheduler are listed too. For whether they ran on time, see [Scheduled tasks](schedule.md).

The charts show runs and failures per day, and how long runs took on average. The table lists every command. Select a column heading to sort by it, such as **Total time** to find what keeps your server busy, and again to reverse the order. Below it are the reasons commands failed, and the latest runs.

Long-running and noisy commands are left out, such as `queue:work`, `schedule:run`, `horizon`, `octane:*` and `tinker`. Add your own under `commands.ignore` in the [config file](laravel-settings.md#publish-the-config-file).

Only the command's name is sent, never its arguments.

## Notifications

Laravel notifications on every channel: mail, database, broadcast, Slack, SMS and custom ones. You see how many were sent and failed for each notification and channel.

The charts show how many were sent and failed per day, and the share that failed. Beside them is a list of your channels, with the failures of each, so you can tell a broken Slack webhook from a broken notification. Select a channel to search the table for it, and a column heading to sort the table. Below it are the reasons they failed, or the latest failures one by one.

Each kind of failure also becomes an [issue](issues.md), so you can resolve it and get alerts for it.

Recipients and content are never sent.

## Mail

Mail sent directly with `Mail::to()->send()`, `queue()` or `Mail::raw()`: sent and failed counts per mailable, and the reason for each failure. The page works like Notifications, with mailers in place of channels.

Mail sent by a notification is counted under Notifications only.

Addresses, subjects and content are never sent.

## Turn them off

```ini
FAULTBOX_COMMANDS_ENABLED=false
FAULTBOX_NOTIFICATIONS_ENABLED=false
FAULTBOX_MAIL_ENABLED=false
```
