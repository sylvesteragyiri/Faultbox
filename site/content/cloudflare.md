# Cloudflare Tunnel and Access

If your domain is on Cloudflare, this is the setup we recommend. Faultbox shows stack traces and internal details of your apps, so the fewer people who can reach it, the better.

- **Cloudflare Tunnel** connects your server to Cloudflare from the inside. You don't open any port for Faultbox, and visitors never see your server's address.
- **Cloudflare Access**, part of Cloudflare Zero Trust, asks people to prove who they are before they even see the Faultbox login page.

## How it fits together

<ol class="flow">
<li><strong>You open <code>errors.example.com</code>.</strong> Cloudflare Access asks you to log in and lets in only the people you listed.</li>
<li><strong>Cloudflare sends the request through the tunnel</strong> to your server. Nobody can connect to the server directly.</li>
<li><strong>Faultbox asks for its own login</strong>, as always.</li>
</ol>

Your Laravel apps report to Faultbox over a private network where possible, without going through Cloudflare at all.

## Before you start

You need a domain on Cloudflare with Zero Trust turned on, and Faultbox [installed with Docker Compose](installation.md). Cloudflare sometimes renames its menus, so yours may differ a little.

> **Create the Access application before the tunnel's address.** In the other order, anyone on the internet can open the login page until you finish.

## 1. Restrict who can get in

In the Cloudflare dashboard:

1. Go to **Zero Trust → Access controls → Applications** and choose **Create new application**.
2. Choose **Self-hosted and private**, then **Add public hostname**, and enter the address for Faultbox, such as `errors.example.com`.
3. Add a policy with the action **Allow**. Under **Include**, choose **Emails** and list each person who needs access.
4. Choose **Create**.

Everyone who isn't listed is refused.

## 2. Create the tunnel

1. Go to **Networking → Tunnels** and choose **Create a tunnel**. Give it a name.
2. Cloudflare shows a command with a long token. Copy only the token.

Add these to `.env`, next to your other settings, with your own token and address:

```ini
COMPOSE_PROFILES=cloudflare
CLOUDFLARE_TUNNEL_TOKEN=paste-the-token-here
FAULTBOX_PUBLIC_URL=https://errors.example.com
FAULTBOX_TRUST_PROXY=true
FAULTBOX_CLIENT_IP_HEADER=CF-Connecting-IP
```

> **Treat the token like a password.** Anyone who has it can run your tunnel.

## 3. Run the tunnel next to Faultbox

`compose.yaml` already contains the tunnel, and `COMPOSE_PROFILES=cloudflare` turns it on. If your file has no `cloudflared` service, [get the current one](data.md#get-the-current-composeyaml) first.

```bash
docker compose up -d
docker compose logs cloudflared
docker port faultbox
```

The last command should show `127.0.0.1:8080`, which only the server itself can reach. If it shows `0.0.0.0:8080`, remove `FAULTBOX_HOST_PORT` from `.env` and run `docker compose up -d` again.

## 4. Connect the address to Faultbox

1. Under **Networking → Tunnels**, open your tunnel and go to **Routes → Add route → Published application**.
2. Enter the same address as in step 1.
3. Set the service URL to `http://faultbox:8080`.

Open the address in a private browser window. You should see **Cloudflare's** login first, then Faultbox's. If Faultbox comes up straight away, check that the Access application has exactly the same address.

## 5. Let your Laravel apps report

Access protects the whole address, including the part your apps report to. The Laravel package can't use the login page, so choose one of these:

### A private address (recommended)

Your apps skip Cloudflare completely, and nothing else needs to be opened.

| Your app runs | `FAULTBOX_DSN` |
|---|---|
| In Docker on the same server | `http://faultbox:8080`, after [joining the Faultbox network](connect-laravel.md#join-the-faultbox-network) |
| On another server in the same private network | `http://10.0.0.5:8080`, with Faultbox's private address |

For the second one, open Faultbox on the private address. In `.env`:

```ini
FAULTBOX_HOST_PORT=10.0.0.5:8080
```

Use your server's own private address, never its public one. This connection isn't encrypted, so use it only on a network you trust.

### A service token

If an app can't reach Faultbox privately, give it a service token: a name and a secret that Access accepts instead of a login. Nothing becomes public.

1. Go to **Zero Trust → Access controls → Service credentials → Service Tokens** and choose **Create Service Token**. Give it a name and a duration, then choose **Generate token**.
2. Copy the Client ID and the Client Secret. The secret is shown only once.
3. Edit your Access application and add a second policy with the action **Service Auth**. Under **Include**, choose **Service Token** and pick the one you made. With **Allow** instead, Access would still ask for a login.

In your Laravel app's `.env`, on one line:

```ini
FAULTBOX_DSN=https://errors.example.com
FAULTBOX_HEADERS="CF-Access-Client-Id: your-client-id, CF-Access-Client-Secret: your-client-secret"
```

> **Tokens expire,** after a year unless you chose otherwise, and reports stop when they do. Refresh the token in Cloudflare before then. The ID and secret stay the same.

### Only the reporting address is public

If you can't use a service token either, let one path through without the Access login:

1. Under **Access controls → Applications**, edit your application.
2. Go to **Destinations → Public path overrides → Manage public paths**.
3. Add `/api/v1/*`, apply, and save.

Use `https://errors.example.com` as the `FAULTBOX_DSN`. The dashboard stays behind Access. Reports still need a project's API key, but anyone on the internet can now try that path, so don't add any other.

Leave the tunnel's **Protect with Access** option off in this case, because it would refuse these requests.

### Check it

Run this in your Laravel app:

```bash
php artisan faultbox:test
```

## 6. Close the server's ports

The tunnel only makes outgoing connections, to Cloudflare on port 7844. Once it works, block incoming traffic in your provider's firewall, except for what you still need.

- **Other websites on the server:** keep their ports open, or move them to the tunnel too.
- **SSH:** make sure you have another way in before you close it, such as your provider's console, or SSH from your own IP address only.

> **A firewall on the server itself may not be enough.** Docker opens published ports around tools such as `ufw`. That's why `compose.yaml` opens Faultbox to the server itself only. Your provider's firewall isn't affected by this.

## Good to know

- **Links in alerts** still work. You may have to log in to Access first.
- **Uptime monitors** can't reach `/health` from outside any more. Check it on the server instead, with `docker compose ps`.
- **Two-factor login** in Faultbox is still worth using, in case someone's email account is taken over.
