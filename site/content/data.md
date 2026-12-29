# Data, backups and upgrades

Everything Faultbox stores is in one SQLite database on the `faultbox-data` volume.

## How long data is kept

| Kind | Default | Includes |
|---|---|---|
| Issues and history | 30 days | Events, failed jobs, command runs, failures, Redis, PostgreSQL and Typesense history, and daily totals |
| Short-lived data | 48 hours | Successful job runs, successful and skipped scheduled runs, slow, repeated and sampled examples, 5-minute and per-minute totals, queue sizes, queue workers, Octane worker details |

Issues themselves are always kept, with their counts and one example. Only their single events are deleted.

An admin can change both under **Settings → Retention**, which shows how much a shorter time would delete. You can also set starting values with `FAULTBOX_RETENTION_DAYS` and `FAULTBOX_SHORT_RETENTION_HOURS`. A value saved in Settings wins.

## How much disk it needs

It depends mostly on how many events you store and how long their stack traces are. Large ones, of about 20 KB each, take roughly 20 GB per million. Successful job runs take about 100 MB for each job a second.

**Settings** shows the size of the database and of each kind of data, with how long each is kept.

## Back up

Stop Faultbox for a moment, so that the copy is complete:

```bash
docker compose stop

docker run --rm -v faultbox-data:/data:ro -v "$PWD":/backup alpine \
  tar czf "/backup/faultbox-$(date +%F).tar.gz" -C /data .

docker compose start
```

Your apps keep working meanwhile. What they report during those seconds may be lost.

> **Back up `FAULTBOX_SECRET` too, in a different place.** Without it, saved passwords and keys for alerts, Redis, PostgreSQL and Typesense can't be read from the backup.

## Restore

This **replaces everything** in the volume:

```bash
docker compose stop

docker run --rm -v faultbox-data:/data -v "$PWD":/backup alpine \
  sh -c 'rm -rf /data/* && tar xzf /backup/faultbox-2026-12-24.tar.gz -C /data'

docker compose start
```

Use the same `FAULTBOX_SECRET` as when the backup was made. Try a restore once before you need it.

## Upgrade Faultbox

Back up first, then:

```bash
docker compose pull
docker compose up -d
docker compose ps
```

The database is updated when the new version starts. If that fails, Faultbox stops and says why in `docker compose logs`, instead of running with a half-updated database.

There is no downgrade. To go back, restore the backup from before the upgrade and [set the old version](#stay-on-one-version).

### Stay on one version

Normally you get `edge`, the latest build. To choose the version yourself, pick a `sha-...` tag from [Docker Hub](https://hub.docker.com/r/sylvesteragyiri/faultbox/tags) and set it in `.env`:

```ini
FAULTBOX_VERSION=sha-3d17f50
```

### Get the current compose.yaml

`docker compose pull` updates Faultbox, but not your `compose.yaml`. To update that too, keep a copy of the old one and compare them:

```bash
cp compose.yaml compose.old.yaml
curl -fsSLO https://raw.githubusercontent.com/sylvesteragyiri/Faultbox/main/compose.yaml
diff compose.old.yaml compose.yaml
```

> **The port is now closed to other machines by default.** Older files opened port 8080 to everyone. If you open Faultbox directly from another computer, [set its private address](deployment.md#open-it-on-a-private-network) before you run `docker compose up -d`.

## Remove Faultbox

`docker compose down` stops it and keeps your data. `docker compose down -v` also **deletes the database**.
