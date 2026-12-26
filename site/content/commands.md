# Commands

Commands for the Faultbox server, and the ones the package adds to your Laravel app.

## In your Laravel app

| Command | What it does |
|---|---|
| `php artisan faultbox:test` | Sends a test exception and explains any problem |
| `php artisan faultbox:flush` | Reports the Octane workers and the queue sizes once. Scheduled every minute for you |

## On the server

The Docker image has no shell, so run commands like this:

```bash
docker exec faultbox /usr/local/bin/faultbox version
```

| Command | What it does |
|---|---|
| `faultbox` | Runs the server |
| `faultbox version` | Prints the version |
| `faultbox healthcheck` | Succeeds if the server is ready |
| `faultbox user create --email EMAIL --role ROLE` | Adds a user. `ROLE` is `admin` (the default) or `member` |
| `faultbox user reset-password --email EMAIL` | Sets a new password and logs the user out |
| `faultbox user disable-mfa --email EMAIL` | Turns off two-factor login |
| `faultbox user set-role --email EMAIL --role ROLE` | Changes a role |

`user create` and `user reset-password` read the password from standard input, which needs `-i`:

```bash
echo 'a-long-password' | docker exec -i faultbox \
  /usr/local/bin/faultbox user create --email sam@example.com --role member
```
