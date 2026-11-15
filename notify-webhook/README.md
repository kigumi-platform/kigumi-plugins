# notify-webhook

kigumi's webhook channel. With it installed, the [notifications](../notifications/README.md) hub sends a group's notifications to HTTP endpoints the administrator names, such as an incident tool, a chat bridge or an automation, once per notification for the group as a whole.

## What it does and does not do

- Provides `notify-channel.v1` ([contract](../../kigumi/spec/capabilities/notify-channel.v1/openapi.yml)) as the channel `webhook`, with named destinations. A group picks destinations by name under **Notifications → Settings** (`webhook/ops`); the URLs, secrets and tokens stay in this plugin's config, never in the catalog or the hub, so nobody who can edit a group can point notifications at an address of their choosing.
- Signs each request as [Standard Webhooks](https://www.standardwebhooks.com) do, so receivers verify it with any of their libraries, and deduplicate on `webhook-id`.
- HTTPS only, certificates checked; plain HTTP only to an endpoint on the same host. Redirects are never followed: a signed request goes to the configured URL and nowhere else. `HTTPS_PROXY` is honoured.
- Sends once: a delivery the hub tries again after a lost answer is not sent again. Sent deliveries are remembered for a week in `sent.json` in its data directory (mode 0600).
- Shows what it sends: the hub's **Deliveries** page asks it (`preview`) for each request, its headers and body, without sending anything. The URL shows as its host only, and secrets as where they come from.
- Not a chat integration: the body is kigumi's own JSON. To post to a chat tool, point a destination at a bridge or a workflow automation that reshapes it.

## Quick start

```yaml
plugins:
  - name: notifications
    run: ./kigumi-plugins/notifications/bin/notifications
  - name: notify-webhook
    run: ./kigumi-plugins/notify-webhook/bin/notify-webhook
    config:
      destinations:
        - name: ops
          title: Ops on-call
          url: https://hooks.example.com/kigumi
          secretFile: /run/secrets/ops-webhook-secret
```

Then, as a member of a group (or an administrator), open **Notifications → Settings**, and under the group's **Destinations** pick **Webhook: Ops on-call**. What the group takes then goes there too, once per notification.

## The request

```http
POST /kigumi HTTP/1.1
Host: hooks.example.com
Content-Type: application/json
User-Agent: kigumi-notify-webhook/0.1.0
webhook-id: 7f3c9e1a2b4d
webhook-timestamp: 1763190000
webhook-signature: v1,<base64 HMAC-SHA256>

{
  "type": "kigumi.notification",
  "timestamp": "2026-11-15T03:40:00Z",
  "data": {
    "destination": "ops",
    "to": {"ref": "group:default/dev", "name": "Dev"},
    "reason": {"type": "group", "ref": "group:default/dev"},
    "notification": {
      "id": "n-01J…",
      "plugin": "workflow-dagu",
      "topic": "run-failed",
      "topicTitle": "Workflow run failed",
      "title": "Back up receipts failed",
      "body": "Started by its schedule in Dagu, took 2s.",
      "url": "https://kigumi.example.com/catalog/workflow/default/receipts-backup/…",
      "severity": "warning",
      "at": "2026-11-15T03:40:00Z",
      "labels": {"dag": "receipts-backup", "status": "failed"},
      "required": false
    }
  }
}
```

| Field | Means |
|---|---|
| `webhook-id` | The delivery's id, the same on every try: deduplicate on it |
| `webhook-timestamp` | When this try was sent, in Unix seconds: refuse old ones (Standard Webhooks suggests five minutes) |
| `webhook-signature` | With `secretFile`: `v1,` and the base64 HMAC-SHA256 of `<webhook-id>.<webhook-timestamp>.<body>`, one per secret, space-separated |
| `Authorization` | With `tokenFile`: `Bearer <token>` |
| `data.notification` | As the sender wrote it: plain text, never markup. `body`, `url`, `topicTitle` and `labels` only when there are some |

### Verifying it

With a Standard Webhooks library, such as Python's `standardwebhooks`:

```python
from standardwebhooks.webhooks import Webhook
Webhook(secret).verify(request.body, request.headers)  # raises if forged or old
```

Or by hand: compute the HMAC-SHA256 of `id.timestamp.body` with the secret (the bytes after `whsec_`, base64-decoded), base64 it, and compare it in constant time with any `v1,` signature in the header.

### Rotating a secret

Put the new secret on a second line of `secretFile`: each request is signed with both, so the receiver can switch whenever it likes. Then remove the old line. Files are read on every send, so nothing restarts.

## Answers

| The endpoint answers | The plugin answers the hub | The hub |
|---|---|---|
| `2xx` | `202`, with `HTTP <status>` and the start of the answer | Marks it sent |
| `429` | `429`, with its `Retry-After` (a minute without one) | Tries again then |
| `408`, `5xx`, or cannot be reached in `timeout` | `503`, with its `Retry-After` (30 seconds without one) | Tries again later, with backoff |
| A redirect | `422` | Marks it failed: configure the URL it points to |
| Another `4xx` | `422` | Marks it failed: fix the destination, then **Try again** on **Deliveries** |

A destination the hub names that is not configured is `422`. Past `sendsPerMinute` for one destination, `429`. A file that cannot be read when sending is `503`, so the delivery waits until it is fixed. Messages name a URL by its host only, never its path or a secret.

## Configuration

| Key | Default | Description |
|---|---|---|
| `destinations` | — | The endpoints groups may pick, up to 50. Required; may be empty. |
| `destinations[].name` | — | What groups pick it by, `webhook/<name>` in their settings: lower-case letters, digits and `-`. |
| `destinations[].title` | the name | What groups see, such as `Ops on-call`. |
| `destinations[].url` | — | Where it posts: `https`, or `http` only to this host. No credentials in it. |
| `destinations[].urlFile` | — | A file holding the URL, instead of `url`, for a URL with a token in it, as chat tools issue them. |
| `destinations[].secretFile` | — | A file holding the signing secret: `whsec_` and base64, as Standard Webhooks writes them, or raw text of at least 16 bytes. One a line, to sign with each while rotating. Without it, requests are not signed. |
| `destinations[].tokenFile` | — | A file holding a token, sent as `Authorization: Bearer`. |
| `timeout` | `10s` | The longest one request may take, as a Go duration from `1s` to `1m`. |
| `sendsPerMinute` | `60` | How many requests each destination gets a minute, in bursts of as many (1 to 6000); the hub tries the rest again later. |

The files are read on every send, so they can be rotated in place, and must be readable when the config is applied. Until the plugin is configured, deliveries are `503` and the hub keeps them for later.

## Development

```sh
make build
make test
```
