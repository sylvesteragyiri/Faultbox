# Deployment

Follow this page before you put Faultbox on a public server.

> **On Cloudflare? Don't expose the server at all.** Use a [Cloudflare Tunnel with Access](cloudflare.md) in place of the proxy setup below. No port is open to the internet, and only people you list can reach the login page.

## Checklist

- Faultbox is behind HTTPS, or a [Cloudflare Tunnel](cloudflare.md)
- Port 8080 isn't open to the internet
- `FAULTBOX_PUBLIC_URL` is your real address
- `FAULTBOX_TRUST_PROXY` is `true`
- `FAULTBOX_SECRET` is stored somewhere safe
- [Backups](data.md#back-up) run regularly
- Admins use [two-factor login](users.md#two-factor-login)

## Put it behind HTTPS

Faultbox serves plain HTTP, so run it behind a proxy that handles HTTPS. Set these in `.env`:

```ini
FAULTBOX_HOST_PORT=127.0.0.1:8080
FAULTBOX_PUBLIC_URL=https://errors.example.com
FAULTBOX_TRUST_PROXY=true
```

The first line makes Faultbox reachable only from the server itself, which is where your proxy runs.

> **Only trust a proxy that nobody can go around.** With `FAULTBOX_TRUST_PROXY=true`, Faultbox believes the visitor's address in the proxy's headers. If port 8080 is also open to the internet, anyone can fake it.

### Caddy

```
errors.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

### Nginx

```nginx
server {
    listen 443 ssl;
    server_name errors.example.com;

    ssl_certificate     /etc/ssl/errors.example.com.pem;
    ssl_certificate_key /etc/ssl/errors.example.com.key;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

### Behind Cloudflare's proxy

If you can't use a [tunnel](cloudflare.md) and have Cloudflare in front of your own proxy, Faultbox would see Cloudflare's address instead of the visitor's. Name the header that holds the real one:

```ini
FAULTBOX_CLIENT_IP_HEADER=CF-Connecting-IP
```

Add the same variable to the `environment` list in `compose.yaml`. Allow only Cloudflare's addresses to reach your proxy.

## Protect the login page

You can add Cloudflare Turnstile to the login page. Create a widget for your hostname, then set both keys:

```ini
FAULTBOX_TURNSTILE_SITE_KEY=...
FAULTBOX_TURNSTILE_SECRET_KEY=...
```

Add both variables to `compose.yaml` too. If Cloudflare can't be reached, nobody can log in until it's back.

## Pass a setting to the container

A variable in `.env` only reaches Faultbox if `compose.yaml` lists it under `environment`. To use any other setting from [Server settings](configuration.md), add a line:

```yaml
    environment:
      FAULTBOX_LOG_LEVEL: ${FAULTBOX_LOG_LEVEL:-info}
```

Then run `docker compose up -d`.

## Health checks

| Address | Answers when |
|---|---|
| `/health` | The server is running |
| `/ready` | The database works and there's room in the queue |

Neither needs a login. The Docker image already checks `/ready` every 30 seconds.

## More memory

Faultbox is set up for 128 MB. If you give the container more, raise Go's limit as well and leave about 64 MB for SQLite:

```yaml
    mem_limit: 256m
    environment:
      GOMEMLIMIT: 192MiB
```
