# Redis monitoring

Faultbox can watch the memory of your Redis servers and warn you before one fills up. The Faultbox server connects to Redis itself, so your Laravel app isn't involved.

## Add a server

As an admin, open **Redis → Add Redis server**. Enter a name and the address, choose **Test connection**, then save.

| Your Redis | URL |
|---|---|
| No password | `redis://redis:6379` |
| With a password | `redis://:password@redis:6379/0` |
| With a user (Redis 6 or later) | `redis://user:password@redis:6379` |
| Over TLS | `rediss://user:password@redis.example.com:6379` |

Faultbox must be able to reach Redis from its own container. If Redis runs in Docker, put both on the same network and use the service name as the host.

The URL is stored encrypted and never shown again.

## What it reads

One `INFO` command every five minutes: memory used, the memory limit, connected clients, number of keys and uptime. It never reads your keys or values.

If you want a user with no other rights:

```
ACL SETUSER faultbox on >choose-a-password -@all +info +select
```

## What the page shows

The charts add up every monitored server: memory, how close the fullest one is to its limit, and connected clients. Choose 24 hours, 7 days or 30 days; each point is the highest figure in its step, so a short spike still shows.

Below them, failing servers come first, then the fullest. Select a column heading to order the list by it, or a server to see its own memory, clients, keys and latest checks. A server that can't be reached keeps its last figures.

## Memory alerts

With alerts on, Faultbox tells you when memory use passes **80%, 90% and 100%** of `maxmemory`. They go to every enabled channel on the [Alerts](alerts.md) page.

Without a `maxmemory` limit in Redis there's nothing to compare with, so these alerts can't work.
