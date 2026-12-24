# Server settings

Faultbox is configured with environment variables. Only `FAULTBOX_SECRET` is required.

With Docker Compose, a variable must also be listed under `environment` in `compose.yaml`: see [Pass a setting to the container](deployment.md#pass-a-setting-to-the-container). Restart Faultbox after a change. It checks every value on start, and stops with a clear message if one is wrong.

## Basics

| Setting | Default | What it does |
|---|---|---|
| `FAULTBOX_SECRET` | Required | At least 32 bytes. Protects forms and encrypts saved passwords and keys. Never change it |
| `FAULTBOX_ADMIN_EMAIL` | None | Email of the first user. Used only while there are no users |
| `FAULTBOX_ADMIN_PASSWORD` | None | Password of the first user, at least 12 characters |
| `FAULTBOX_PUBLIC_URL` | From the request | Your public address, used in alert links and setup instructions |
| `FAULTBOX_PORT` | `8080` | Port the server listens on, inside the container |
| `FAULTBOX_DATABASE_PATH` | `/data/faultbox.db` in Docker | The database file |
| `FAULTBOX_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |

`FAULTBOX_HOST_PORT` is used by `compose.yaml`, not by Faultbox itself. It sets the port on your machine.

## Proxy and login

| Setting | Default | What it does |
|---|---|---|
| `FAULTBOX_TRUST_PROXY` | `false` | Believes the visitor's address and HTTPS status from your proxy. Read [Deployment](deployment.md#put-it-behind-https) first |
| `FAULTBOX_CLIENT_IP_HEADER` | None | Header with the visitor's address, such as `CF-Connecting-IP`. Needs `FAULTBOX_TRUST_PROXY=true` |
| `FAULTBOX_TURNSTILE_SITE_KEY` | None | Cloudflare Turnstile on the login page. Set both keys or neither |
| `FAULTBOX_TURNSTILE_SECRET_KEY` | None | The matching secret key |

## Data retention

| Setting | Default | What it does |
|---|---|---|
| `FAULTBOX_RETENTION_DAYS` | `30` | Days to keep events and history |
| `FAULTBOX_SHORT_RETENTION_HOURS` | `48` | Hours to keep short-lived data, from 1 to 168 |

Values saved on the Settings page win. [How long data is kept](data.md#how-long-data-is-kept) lists what each one covers.

## Limits

The defaults suit the 128 MB container. Higher queue limits need more memory.

| Setting | Default | What it does |
|---|---|---|
| `FAULTBOX_RATE_LIMIT` | `50` | Events a second for each project |
| `FAULTBOX_RATE_BURST` | `200` | How many may arrive at once |
| `FAULTBOX_MAX_EVENT_KB` | `256` | Largest event, in KB |
| `FAULTBOX_QUEUE_SIZE` | `1000` | Events waiting to be stored |
| `FAULTBOX_QUEUE_MAX_MB` | `32` | Memory those events may use, in MB |
| `FAULTBOX_SHUTDOWN_TIMEOUT` | `10s` | Time to finish open requests when stopping |
