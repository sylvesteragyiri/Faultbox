# Deployment

Follow this page before you put Faultbox on a public server.

> **On Cloudflare? Don't expose the server at all.** Use a [Cloudflare Tunnel with Access](cloudflare.md) in place of the proxy setup below. No port is open to the internet, and only people you list can reach the login page.

## Checklist

- Faultbox is behind HTTPS, or a [Cloudflare Tunnel](cloudflare.md)
- Port 8080 isn't open to the internet: `docker port faultbox` doesn't show `0.0.0.0`
- `FAULTBOX_PUBLIC_URL` is your real address
- `FAULTBOX_TRUST_PROXY` is `true`
- `FAULTBOX_SECRET` is stored somewhere safe
- [Backups](data.md#back-up) run regularly
- Admins use [two-factor login](users.md#two-factor-login)
- You've gone through [Your part](security.md#your-part) on the Security page

## Put it behind HTTPS

Faultbox serves plain HTTP, so run it behind a proxy that handles HTTPS. Set these in `.env`:

```ini
FAULTBOX_PUBLIC_URL=https://errors.example.com
FAULTBOX_TRUST_PROXY=true
```

By default, Faultbox can be reached only from the server itself, which suits a proxy installed there. If your proxy runs in Docker, put it on the `faultbox` network and use `http://faultbox:8080` in place of `127.0.0.1:8080` below.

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

Allow only Cloudflare's addresses to reach your proxy.

## Open it on a private network

To reach Faultbox from other machines on a VPN or private network, use the server's **private** address in `.env`:

```ini
FAULTBOX_HOST_PORT=10.0.0.5:8080
FAULTBOX_PUBLIC_URL=http://10.0.0.5:8080
```

This connection isn't encrypted, so use it only on a network you trust.

## Protect the login page

You can add Cloudflare Turnstile to the login page. Create a widget for your hostname, then set both keys:

```ini
FAULTBOX_TURNSTILE_SITE_KEY=...
FAULTBOX_TURNSTILE_SECRET_KEY=...
```

If Cloudflare can't be reached, nobody can log in until it's back.

## Change a setting

`compose.yaml` already passes on everything in [Server settings](configuration.md). Set the variable in `.env`, then run:

```bash
docker compose up -d
```

An older `compose.yaml` may lack some of them. [Get the current one](data.md#get-the-current-composeyaml).

## Health checks

| Address | Answers when |
|---|---|
| `/health` | The server is running |
| `/ready` | The database works and there's room in the queue |

Neither needs a login. The Docker image already checks `/ready` every 30 seconds.

## More memory

Faultbox is set up for 128 MB. If you give the container more, raise Go's limit as well and leave about 64 MB for SQLite. Create `compose.override.yaml` next to `compose.yaml`, and Compose combines the two:

```yaml
services:
  faultbox:
    mem_limit: 256m
    environment:
      GOMEMLIMIT: 192MiB
```
