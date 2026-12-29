# PostgreSQL user

> **PostgreSQL monitoring isn't available yet.** You can create its user now, so it's ready when it is.

Faultbox will connect with a user that can see statistics and nothing else. If its password ever leaks, nobody can use it to read, change or delete your data.

## Create the user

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

## Check it

```sql
SELECT rolsuper, rolcreaterole, rolcreatedb, rolreplication, rolbypassrls,
       pg_has_role('faultbox', 'pg_read_all_stats', 'member') AS can_monitor
FROM pg_roles
WHERE rolname = 'faultbox';
```

`can_monitor` must be true and everything else false.

## The connection URL

```
postgres://faultbox:choose-a-long-password@192.168.1.10:5432/postgres?sslmode=require
```

Use the `postgres` database at the end, not your app's. Without TLS on the server, use `sslmode=disable`, and only on a private network.

## What the user can and can't do

| Can | Can't |
|---|---|
| See connections, locks, sizes and other statistics | Read, change or delete rows |
| See the text of running queries, which can contain values | Drop tables or databases |
| Open 3 connections at a time | Create users or databases |

This holds as long as you don't give the user, or everyone (`PUBLIC`), rights on your tables.

## Keep it out of your app's database

PostgreSQL lets every user connect to every database. The `faultbox` user can't read your rows there, but it can see the names of your tables. To close that too, replace the names and run:

```sql
GRANT CONNECT, TEMPORARY ON DATABASE your_app TO your_app_user;
REVOKE CONNECT, TEMPORARY ON DATABASE your_app FROM PUBLIC;
```

> **This affects every user of that database.** Run the `GRANT` for each user that needs it first, or your app can lose access.
