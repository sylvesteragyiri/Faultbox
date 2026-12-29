# Security

Faultbox holds stack traces and internal details of your apps, so treat it like a database: few people should be able to reach it. This page shows what is protected from the start, and what is up to you.

## What compose.yaml locks down

You get these without setting anything:

| Protection | What it does |
|---|---|
| Port open to the server only | Other machines can't connect until you decide how |
| `read_only` | The container can't change its own files. It can write only to the data volume |
| `cap_drop: ALL` | Removes every special Linux permission |
| `no-new-privileges` | A process can't gain more rights than it started with |
| Not run as root | Faultbox runs as an ordinary user without a login shell |
| No shell in the image | There are no tools inside for an attacker to use |
| `mem_limit`, `cpus`, `pids_limit` | A problem in Faultbox can't take the whole server down |
| Log rotation | Logs stay under 30 MB |

Check it on your server:

```bash
docker inspect faultbox --format \
  'read-only={{.HostConfig.ReadonlyRootfs}} dropped={{.HostConfig.CapDrop}} {{.HostConfig.SecurityOpt}}'

docker port faultbox
```

You should see `read-only=true dropped=[ALL] [no-new-privileges:true]` and `127.0.0.1:8080`.

## What Faultbox does itself

- **Passwords** are hashed with bcrypt. API keys and login sessions are stored only as hashes.
- **Saved secrets**, such as SMTP passwords and the logins for Redis, PostgreSQL and Typesense servers, are encrypted with a key made from `FAULTBOX_SECRET`.
- **Sensitive values** are removed from reports in your app, and again on the server. See [What is sent](how-it-works.md#what-is-sent-and-what-isnt).
- **PostgreSQL users** that could do more than monitor are [refused](postgres.md#why-a-user-can-be-refused), so a leaked password can't damage your database.
- **Typesense keys** are [checked the same way](typesense.md#why-a-key-can-be-refused), as far as Typesense allows.
- **Failed logins** are limited by email and by IP address, and recorded in the [audit log](users.md#audit-log).
- **Browser protections:** a strict content policy, protected forms, and no loading inside other sites.
- **Incoming data** is limited in size and rate for each project.

## Your part

### Keep it off the public internet

In order of preference:

1. [Cloudflare Tunnel and Access](cloudflare.md): no open ports, and only people you list reach the login page.
2. A VPN or private network, with [Faultbox open only on the private address](deployment.md#open-it-on-a-private-network).
3. Your own [HTTPS proxy](deployment.md#put-it-behind-https), with [Turnstile](deployment.md#protect-the-login-page) on the login page.

> **Never publish port 8080 on a public address.** Faultbox itself serves plain HTTP, so passwords would cross the internet unencrypted. A firewall such as `ufw` doesn't help, because Docker opens published ports around it.

### Protect the settings file

`.env` holds your secret, so only you should be able to read it:

```bash
chmod 600 .env
```

After your first login, delete `FAULTBOX_ADMIN_EMAIL` and `FAULTBOX_ADMIN_PASSWORD` from `.env` and run `docker compose up -d`. They aren't needed again. Never commit `.env` to Git.

### Protect the accounts

- Turn on [two-factor login](users.md#two-factor-login) for every admin.
- Give people the **member** role unless they manage Faultbox.
- Use one project, and so one API key, for each app. If a key leaks, regenerate only that one.

### Choose when to update

The `edge` version changes with every build. To update only when you decide to, [set a fixed version](data.md#stay-on-one-version). Keep Docker and the server up to date too. Before Docker 28, other machines on the same local network could reach ports meant only for the server itself.

### Encrypt disks and backups

The database isn't encrypted as a whole: only saved passwords and keys are. Use an encrypted disk if someone could copy it, and store [backups](data.md#back-up) as carefully as the original.

## What this doesn't protect against

- **Anyone who can use Docker on the server** can read the settings and the data. Give that access to as few people as possible.
- **Secrets in exception messages** or in the path of an address can't always be recognized. Keep them out of both.
- **Admins** can make Faultbox connect to other addresses through webhooks, email, and Redis, PostgreSQL and Typesense checks. Only make people you trust admins.
