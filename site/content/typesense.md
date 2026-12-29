# Typesense monitoring

Faultbox can watch your [Typesense](https://typesense.org/) search servers: whether search is up, how full memory and disk are, and how fast searches are. The Faultbox server connects to Typesense itself, so your Laravel app isn't involved.

Typesense keeps its whole index in memory, so the index grows with your data until the machine is full. By default nothing stops it, and the operating system may then end Typesense. The alerts warn you before that.

It's made for Typesense 0.25.2 to 30, on your own servers. Typesense Cloud hasn't been tried.

## Create the key

Faultbox uses an API key that can read statistics and nothing else. If it ever leaks, nobody can use it to search, read, change or delete your data.

Run this once, with your own address and admin key:

```bash
curl "http://localhost:8108/keys" -X POST \
  -H "X-TYPESENSE-API-KEY: YOUR_ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"description":"Faultbox monitoring","actions":["metrics.json:list","stats.json:list","debug:list"],"collections":["*"]}'
```

The new key is the `value` in the answer. Copy it now, because Typesense never shows it in full again.

## Add a server

As an admin, open **Typesense → Add Typesense server**. Enter a name, the address and the key, choose **Test connection**, then save.

```
http://typesense:8108
```

- Faultbox must be able to reach the address from its own container, where `localhost` is Faultbox itself.
- Use `http://` only on a private network, because it sends the key unencrypted. With `https://`, the certificate is always checked.
- **Clusters:** add each node as its own server, not the load balancer. Memory and disk belong to one machine.
- **Containers:** if Typesense has a memory limit, enter it under **Memory limit**. Typesense reports the memory of the whole machine, so it would look emptier than it is.

The address and key are stored encrypted and never shown again. To change the address, enter the key again too.

### Why a key can be refused

Faultbox connects before it saves, and refuses any key that could do more than monitor, such as the admin key or the one your app uses. Nothing is saved then, and there's no way around it. The message lists what was found.

A key can't tell Faultbox what it may do. So Faultbox tries requests that the key must not be allowed to make, written so that they can't change anything even if they are.

> **Some rights can't be found this way:** taking snapshots, changing the server's settings, and reading or changing records in certain collections only. Always create the key with the command above.

## What the pages show

The list has every server with its memory, disk, searches a second and search time. Failing and unhealthy servers come first, then the fullest. Select a server for charts of 24 hours, 7 days or 30 days:

- **Memory:** the whole machine's, and Typesense's own
- **Disk** and **CPU** of the machine
- **Searches** and **writes** a second, and how long they take on average
- **Writes waiting:** accepted, but not in the index yet

Servers are checked every minute. A server that can't be checked keeps its last figures, and a dash means there is no figure.

> **Speed covers 10 seconds of each minute,** because that's what Typesense reports. Short slowdowns can be missed.

| Status | Meaning |
|---|---|
| Out of memory, out of disk | Typesense refuses new and changed records. Searches still work |
| Not ready | It's loading its data or lags behind. Normal for a while after a restart |
| No leader | The nodes of its cluster can't agree on a leader, so records can't be changed |
| Failing | Faultbox can't reach it, or the key no longer works |

## Alerts

Turn on **Send alerts for this server** in its settings. Alerts go to every enabled channel on the [Alerts](alerts.md) page.

| Alert | When |
|---|---|
| Can't be checked | 3 checks in a row failed. You're also told when it works again |
| Unhealthy | Out of memory or disk: at once. Not ready or no leader: after 5 checks in a row, so a normal restart stays quiet. You're also told when it's healthy again |
| Memory, disk | Use passes 80%, 90% or 95% |
| Slow searches | The average is over your limit in 5 checks in a row. Off until you set a limit |

You get each alert once. It's sent again if the problem gets worse, or comes back after being gone for 15 minutes.

## What it reads

Only Typesense's health, statistics and version. What people search for, your records and the names of your collections are never stored.

## Good to know

- Faultbox monitors up to 20 Typesense servers.
- If Laravel Scout updates your index through a queue, failed updates show up under [Jobs](queues.md).
