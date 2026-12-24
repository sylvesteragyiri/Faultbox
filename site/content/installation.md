# Installation

You can have Faultbox running in a few minutes with Docker Compose. This page covers the server; the next one connects your Laravel app.

## Install with Docker Compose

### 1. Create the Compose file

Make a folder for Faultbox and download the file into it:

```bash
mkdir faultbox && cd faultbox
curl -fsSLO https://raw.githubusercontent.com/sylvesteragyiri/Faultbox/main/compose.yaml
```

Or save this as `compose.yaml` yourself. It's the same file:

```yaml
# Faultbox with Docker Compose. Put your values in .env, next to this file.
# Guide: https://sylvesteragyiri.github.io/Faultbox/installation.html

# Limits shared by every service here.
x-hardened: &hardened
  restart: unless-stopped
  read_only: true # nothing in the image can be changed
  cap_drop: [ALL] # no Linux root powers
  security_opt: ["no-new-privileges:true"]
  networks: [faultbox]
  logging: # logs can't fill the disk
    driver: json-file
    options: { max-size: 10m, max-file: "3" }

services:
  faultbox:
    <<: *hardened
    image: docker.io/sylvesteragyiri/faultbox:${FAULTBOX_VERSION:-edge}
    container_name: faultbox
    # Only this machine can connect, unless you change FAULTBOX_HOST_PORT.
    ports:
      - "${FAULTBOX_HOST_PORT:-127.0.0.1:8080}:8080"
    volumes:
      - faultbox-data:/data # the only place Faultbox can write
    mem_limit: 128m
    cpus: 0.5
    pids_limit: 100
    stop_grace_period: 20s # longer than FAULTBOX_SHUTDOWN_TIMEOUT
    environment:
      # Storage
      FAULTBOX_SECRET: ${FAULTBOX_SECRET:?set FAULTBOX_SECRET in .env (openssl rand -base64 48)}
      FAULTBOX_PORT: "8080"
      FAULTBOX_DATABASE_PATH: /data/faultbox.db
      SQLITE_TMPDIR: /data # large sorts use the disk, not memory

      # First user, created only while there are none
      FAULTBOX_ADMIN_EMAIL: ${FAULTBOX_ADMIN_EMAIL:-}
      FAULTBOX_ADMIN_PASSWORD: ${FAULTBOX_ADMIN_PASSWORD:-}

      # Address and proxy
      FAULTBOX_PUBLIC_URL: ${FAULTBOX_PUBLIC_URL:-http://localhost:8080}
      FAULTBOX_TRUST_PROXY: ${FAULTBOX_TRUST_PROXY:-false}
      FAULTBOX_CLIENT_IP_HEADER: ${FAULTBOX_CLIENT_IP_HEADER:-}

      # Cloudflare Turnstile on the login page (set both)
      FAULTBOX_TURNSTILE_SITE_KEY: ${FAULTBOX_TURNSTILE_SITE_KEY:-}
      FAULTBOX_TURNSTILE_SECRET_KEY: ${FAULTBOX_TURNSTILE_SECRET_KEY:-}

      # Retention, limits and logging (empty means the default)
      FAULTBOX_RETENTION_DAYS: ${FAULTBOX_RETENTION_DAYS:-}
      FAULTBOX_SHORT_RETENTION_HOURS: ${FAULTBOX_SHORT_RETENTION_HOURS:-}
      FAULTBOX_RATE_LIMIT: ${FAULTBOX_RATE_LIMIT:-}
      FAULTBOX_RATE_BURST: ${FAULTBOX_RATE_BURST:-}
      FAULTBOX_MAX_EVENT_KB: ${FAULTBOX_MAX_EVENT_KB:-}
      FAULTBOX_QUEUE_SIZE: ${FAULTBOX_QUEUE_SIZE:-}
      FAULTBOX_QUEUE_MAX_MB: ${FAULTBOX_QUEUE_MAX_MB:-}
      FAULTBOX_SHUTDOWN_TIMEOUT: ${FAULTBOX_SHUTDOWN_TIMEOUT:-}
      FAULTBOX_LOG_LEVEL: ${FAULTBOX_LOG_LEVEL:-}

  # Optional: starts only with COMPOSE_PROFILES=cloudflare in .env.
  # Guide: https://sylvesteragyiri.github.io/Faultbox/cloudflare.html
  cloudflared:
    <<: *hardened
    profiles: [cloudflare]
    image: cloudflare/cloudflared:${CLOUDFLARED_VERSION:-latest}
    container_name: faultbox-tunnel
    command: tunnel --no-autoupdate run
    depends_on: [faultbox]
    mem_limit: 256m
    cpus: 0.5
    pids_limit: 100
    environment:
      TUNNEL_TOKEN: ${CLOUDFLARE_TUNNEL_TOKEN:-}
      TUNNEL_METRICS: 127.0.0.1:20241 # not reachable from other containers

volumes:
  faultbox-data:
    name: faultbox-data

networks:
  faultbox:
    name: faultbox
```

You don't need to edit it: your settings go in `.env`. [Security](security.md#what-composeyaml-locks-down) explains the restrictions in it.

### 2. Create the settings file

Generate a secret:

```bash
openssl rand -base64 48
```

Then save this as `.env` next to `compose.yaml`, with your own values:

```ini
FAULTBOX_SECRET='paste-the-generated-secret-here'
FAULTBOX_ADMIN_EMAIL=you@example.com
FAULTBOX_ADMIN_PASSWORD='a-password-of-12-or-more-characters'
FAULTBOX_PUBLIC_URL=http://localhost:8080
```

Make sure only you can read it:

```bash
chmod 600 .env
```

> **Keep the secret safe, and never change it.** It encrypts the SMTP passwords, API keys, webhook secrets and Redis URLs you save in Faultbox. With a different secret, they can't be read any more.

### 3. Start it

```bash
docker compose pull
docker compose up -d
docker compose ps
```

Wait until the status says `healthy`. The database is created on the first start.

### 4. Log in

Open `http://localhost:8080` **on the same machine** and log in with the email and password from `.env`. They create the first user only while there are no users, so changing them later has no effect. Change your password under **Account** instead.

Is Faultbox on another machine? It accepts connections only from its own machine until you choose how to open it. For a quick look, make an SSH tunnel from your computer, then open the same address:

```bash
ssh -L 8080:127.0.0.1:8080 you@your-server
```

For daily use, see [Deployment](deployment.md).

## Install with one command

Without Compose:

```bash
docker network create faultbox

docker run -d --name faultbox --restart unless-stopped \
  --network faultbox -p 127.0.0.1:8080:8080 \
  -v faultbox-data:/data \
  -e FAULTBOX_SECRET="paste-the-generated-secret-here" \
  -e FAULTBOX_ADMIN_EMAIL=you@example.com \
  -e FAULTBOX_ADMIN_PASSWORD='a-password-of-12-or-more-characters' \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  --memory 128m --cpus 0.5 --pids-limit 100 \
  docker.io/sylvesteragyiri/faultbox:edge
```

## Use a different port

Set `FAULTBOX_HOST_PORT` in `.env` and run `docker compose up -d` again. Change `FAULTBOX_PUBLIC_URL` to match:

```ini
FAULTBOX_HOST_PORT=127.0.0.1:9000
FAULTBOX_PUBLIC_URL=http://localhost:9000
```

Keep `127.0.0.1:` in front. With only a port number, Docker opens it to every machine that can reach yours.

## Going to production

Before you use Faultbox on a public server, read [Deployment](deployment.md). It covers HTTPS, reverse proxies and private networks. [Security](security.md) lists what is protected already and what you should do yourself. If your domain is on Cloudflare, we recommend [Cloudflare Tunnel and Access](cloudflare.md), which keeps your server off the public internet.
