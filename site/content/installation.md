# Installation

You can have Faultbox running in a few minutes with Docker Compose. This page covers the server; the next one connects your Laravel app.

## Install with Docker Compose

### 1. Create the Compose file

Make a folder for Faultbox and save this in it as `compose.yaml`:

```yaml
services:
  faultbox:
    image: docker.io/sylvesteragyiri/faultbox:edge
    container_name: faultbox
    restart: unless-stopped
    ports:
      - "${FAULTBOX_HOST_PORT:-8080}:8080"
    environment:
      FAULTBOX_SECRET: ${FAULTBOX_SECRET:?set FAULTBOX_SECRET}
      FAULTBOX_ADMIN_EMAIL: ${FAULTBOX_ADMIN_EMAIL:-}
      FAULTBOX_ADMIN_PASSWORD: ${FAULTBOX_ADMIN_PASSWORD:-}
      FAULTBOX_PUBLIC_URL: ${FAULTBOX_PUBLIC_URL:-http://localhost:8080}
      FAULTBOX_TRUST_PROXY: ${FAULTBOX_TRUST_PROXY:-false}
      FAULTBOX_RETENTION_DAYS: ${FAULTBOX_RETENTION_DAYS:-30}
    volumes:
      - faultbox-data:/data
    mem_limit: 128m
    cpus: 0.5
    networks:
      - faultbox

volumes:
  faultbox-data:
    name: faultbox-data

networks:
  faultbox:
    name: faultbox
```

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

> **Keep the secret safe, and never change it.** It encrypts the SMTP passwords, API keys, webhook secrets and Redis URLs you save in Faultbox. With a different secret, they can't be read any more.

### 3. Start it

```bash
docker compose pull
docker compose up -d
docker compose ps
```

Wait until the status says `healthy`. The database is created on the first start.

### 4. Log in

Open `http://localhost:8080` and log in with the email and password from `.env`. They create the first user only while there are no users, so changing them later has no effect. Change your password under **Account** instead.

## Install with one command

Without Compose:

```bash
docker network create faultbox

docker run -d --name faultbox --restart unless-stopped \
  --network faultbox -p 8080:8080 \
  -v faultbox-data:/data \
  -e FAULTBOX_SECRET="paste-the-generated-secret-here" \
  -e FAULTBOX_ADMIN_EMAIL=you@example.com \
  -e FAULTBOX_ADMIN_PASSWORD='a-password-of-12-or-more-characters' \
  --memory 128m --cpus 0.5 \
  docker.io/sylvesteragyiri/faultbox:edge
```

## Use a different port

Set `FAULTBOX_HOST_PORT` in `.env` and run `docker compose up -d` again. Change `FAULTBOX_PUBLIC_URL` to match:

```ini
FAULTBOX_HOST_PORT=9000
FAULTBOX_PUBLIC_URL=http://localhost:9000
```

## Going to production

Before you use Faultbox on a public server, read [Deployment](deployment.md). It covers HTTPS, reverse proxies and backups. If your domain is on Cloudflare, we recommend [Cloudflare Tunnel and Access](cloudflare.md), which keeps your server off the public internet.
