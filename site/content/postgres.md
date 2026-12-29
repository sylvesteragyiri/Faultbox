# PostgreSQL monitoring

Faultbox can watch your PostgreSQL servers: how many connections are left, which queries are stuck and what blocks them, and how fast your databases grow. The Faultbox server connects to PostgreSQL itself, so your Laravel app isn't involved.

It works with PostgreSQL 15 and newer.

## Create the user

Faultbox connects with a user that can see statistics and nothing else. If its password ever leaks, nobody can use it to read, change or delete your data.

Run this on your PostgreSQL server as an admin, in `psql`, pgAdmin or any other SQL tool. Use your own long, random password. Letters and digits are easiest, because other characters may need encoding in the URL.

```sql
CREATE ROLE faultbox LOGIN PASSWORD 'choose-a-long-password' CONNECTION LIMIT 3;
GRANT pg_read_all_stats TO faultbox;
```

It doesn't matter which database you're connected to: users belong to the whole server.

If PostgreSQL runs in Docker, this opens `psql` in the container. Replace `postgres` with your container's name, and the second one with your admin user:

```bash
docker exec -it postgres psql -U postgres
```

To change the password later:

```sql
ALTER ROLE faultbox PASSWORD 'a-new-long-password';
```

## Add a server

As an admin, open **PostgreSQL → Add PostgreSQL server**. Enter a name and the URL, choose **Test connection**, then save.

```
postgres://faultbox:choose-a-long-password@db.example.com:5432/postgres?sslmode=verify-full
```

Use the `postgres` database at the end, not your app's.

| `sslmode` | Meaning |
|---|---|
| `verify-full` | Encrypted, and the server's certificate is checked. Best over the internet |
| `require` | Encrypted, without checking who answers. Used if you leave it out |
| `disable` | Not encrypted. Only for a private network |

Faultbox must be able to reach PostgreSQL from its own container. Connect to PostgreSQL itself, not to a pooler such as PgBouncer. The URL is stored encrypted and never shown again.

### Why a user can be refused

Faultbox connects before it saves, and refuses any user that could do more than monitor: a superuser, your app's own user, or one that owns something, was given rights on tables or belongs to another role. Nothing is saved then, and there's no way around it. The message lists what was found.

If the cause is a right that **every** user has, the message shows the SQL that ends it. Servers first set up before PostgreSQL 15 often let everyone create tables in the `public` schema.

The user is checked again later. If it has gained rights, Faultbox stops reading and shows the server as failing.

## What the pages show

The list has every server with its connections, its longest running query, blocked queries and size. Failing servers come first, then the fullest. Select a server for more:

- **Stuck now:** transactions open for 30 seconds or more, queries waiting for a lock, and what they wait for.
- **Charts** for 24 hours, 7 days or 30 days: connections, transactions, the longest transaction, cache hit rate, temporary files and size.
- **Who holds connections:** by user, application and database.
- **Databases:** the size of each, and how much it changed.

Servers are checked every minute, and sizes are read every hour. A server that can't be checked keeps its last figures.

> **Cache hit rate** only covers PostgreSQL's own memory. The rest may still come from the operating system's memory, so a low rate doesn't always mean slow.

## Alerts

Turn on **Send alerts for this server** in its settings. Alerts go to every enabled channel on the [Alerts](alerts.md) page.

| Alert | When |
|---|---|
| Can't be checked | 3 checks in a row failed. You're also told when it works again |
| Connections | Use passes 80%, 90% or 100% of the limit |
| Open transaction | One is open for 5 minutes, or your own limit |
| Blocked query | One has waited for a lock for 1 minute, or your own limit |

You get each alert once. It's sent again if the problem gets worse, or comes back after being gone for 15 minutes.

Backups keep one transaction open while they run, so `pg_dump` doesn't raise the open transaction alert. Add other applications under **Applications that may run long**, with the name PostgreSQL shows as `application_name`.

## What it reads

Only PostgreSQL's own statistics, never your tables. The text of a stuck query is stored until the next check, with its values replaced by `?`.

| The user can | The user can't |
|---|---|
| See connections, locks, sizes and other statistics | Read, change or delete rows |
| See the text of running queries, which can contain values | Drop tables or databases |
| Open 3 connections at a time | Create users or databases |

Someone with its password could still run heavy queries over those connections. Allow the user only from Faultbox's address, with a firewall or `pg_hba.conf`.

Faultbox can't see rights that everyone has on tables in **other** databases of the server than the one in the URL. The next section closes that.

## Keep it out of your app's database

PostgreSQL lets every user connect to every database. The `faultbox` user can't read your rows there, but it can see the names of your tables. To close that too, replace the names and run:

```sql
GRANT CONNECT, TEMPORARY ON DATABASE your_app TO your_app_user;
REVOKE CONNECT, TEMPORARY ON DATABASE your_app FROM PUBLIC;
```

> **This affects every user of that database.** Run the `GRANT` for each user that needs it first, or your app can lose access.

## Good to know

- A **serverless database** that sleeps when nobody uses it is kept awake by the checks, which can cost money. Don't monitor those.
- Faultbox monitors up to 20 PostgreSQL servers.
- Problems shorter than a minute can be missed. Deadlocks, rollbacks and temporary files are always counted.
