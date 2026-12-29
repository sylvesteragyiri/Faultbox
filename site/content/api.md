# HTTP API

The Laravel package uses this API for you. Use it directly to send errors from something that isn't a Laravel app, such as a script.

## Authentication

Send the project's API key with every request:

```
Authorization: Bearer fbx_...
```

The header `X-Faultbox-Key: fbx_...` works too, and wins if you send both. Use it when a proxy in front of Faultbox needs `Authorization` for its own login.

## Endpoints

| Endpoint | What it does |
|---|---|
| `POST /api/v1/events` | Reports an exception or a message |
| `POST /api/v1/queue-failures` | Reports a failed job |
| `POST /api/v1/telemetry` | Takes the package's batches: requests, job runs, outgoing calls and so on |
| `GET /api/v1/projects/me` | Shows which project a key belongs to |

## Check your key

```bash
curl -H "Authorization: Bearer $FAULTBOX_API_KEY" \
  https://errors.example.com/api/v1/projects/me
```

## Send an exception

```bash
curl https://errors.example.com/api/v1/events \
  -H "Authorization: Bearer $FAULTBOX_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "event_id": "'"$(uuidgen)"'",
    "timestamp": "'"$(date -u +%Y-%m-%dT%H:%M:%SZ)"'",
    "environment": "production",
    "exception": {
      "type": "ImportFailed",
      "message": "Could not read products.csv",
      "frames": [
        {"file": "/srv/import/run.py", "line": 88, "function": "load"}
      ]
    }
  }'
```

The server answers `202` when the event is in its queue, and stores it a moment later:

```json
{"id": "0192f3a4-5b6c-7d8e-9f01-23456789abcd", "status": "accepted"}
```

| Field | Rules |
|---|---|
| `event_id` | Required. A UUID. Use the same one when you retry, and the event is stored only once |
| `timestamp` | Required. At most 24 hours old |
| `environment` | Required. Must be one the project accepts |
| `exception` | `type`, and optionally `message` and `frames`, with the newest call first |
| `message` | Use this instead of `exception` for a plain message |
| `level` | Optional. `error` unless you set it |
| `release`, `user`, `context`, `request`, `correlation_id` | Optional |

## Send a failed job

The same body, plus a `job`, to `/api/v1/queue-failures`:

```json
{
  "job": {
    "name": "SyncInvoices",
    "queue": "integrations",
    "connection": "redis",
    "attempts": 3,
    "max_tries": 3,
    "kind": "terminal"
  }
}
```

`kind` is `terminal`, `manual` or `attempt`: see [Failed jobs](queues.md#failed-jobs).

## Errors

```json
{"error": {"code": "invalid_api_key", "message": "..."}}
```

| Status | Meaning | Try again? |
|---|---|---|
| `400` | The body isn't valid JSON | No |
| `401` | The key is missing or wrong | No |
| `403` | The project is disabled | No |
| `413` | The body is over 256 KB | No, make it smaller |
| `415` | The body isn't `application/json` | No |
| `422` | A field is wrong. `details` says which | No |
| `429` | Too many events. The limit is 50 a second | Yes, after `Retry-After` |
| `503` | The server is busy or restarting | Yes, after `Retry-After` |
