# Receiving webhooks

For whoever writes the endpoint that gets kigumi's [webhooks](../README.md). In short:

1. [Check the signature](#check-the-signature), and refuse old requests.
2. Skip a `webhook-id` you have already handled. The same request can come twice.
3. Answer `2xx` within 10 seconds. That is the default limit, so do slow work afterwards.

## The request

A notification looks like this. For an event, see [Event subscriptions](event-subscriptions.md#what-the-receiver-gets).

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
    "destination": "default/dev-pager",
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

| Header | Means |
|---|---|
| `webhook-id` | The delivery's id, the same on every try. |
| `webhook-timestamp` | When this try was sent, in Unix seconds. |
| `webhook-signature` | One or more signatures, separated by spaces. Only with a `signingSecret`. |
| `Authorization` | Only with [`auth`](../README.md#auth-and-tls). |
| Others | The webhook's own [`headers`](../README.md#your-own-headers). |

| Field in the body | Means |
|---|---|
| `data.notification` | What the sender wrote, always as plain text. `body`, `url`, `topicTitle`, `labels` and `timestamps` are there only if they have something. |
| `data.notification.timestamps` | The times in the title and body, by name, in UTC. |
| `data.to.timezone` | The zone those times are written in: the group's, else kigumi's. Only with `timestamps`. |

## Check the signature

kigumi signs as [Standard Webhooks](https://www.standardwebhooks.com) does, so you can use any of its libraries. In Python:

```python
from standardwebhooks.webhooks import Webhook
Webhook(secret).verify(request.body, request.headers)  # raises if forged or old
```

To do it yourself:

1. Take the secret's bytes: what comes after `whsec_`, base64-decoded.
2. Compute the HMAC-SHA256 of `<webhook-id>.<webhook-timestamp>.<body>`, and encode it as base64.
3. Compare it, in constant time, with each signature in the header that starts with `v1,`. One match is enough. There are two while the team changes its secret.
4. Refuse a `webhook-timestamp` that is too old. Standard Webhooks suggests five minutes.

## What to answer

| Answer | kigumi |
|---|---|
| `2xx` | Is done. |
| `408`, `429`, `5xx` | Tries again, after your `Retry-After` if you send one. |
| Another `4xx`, or a redirect | Gives up. |
