# notify-webhook

kigumi's webhook channel. Teams declare their endpoints as `Webhook` entities in the catalog, such as an incident tool, a chat bridge or an automation, and route their notifications there with a [NotificationPolicy](../notifications/docs/routing.md#notification-policies). The [notifications](../notifications/README.md) hub hands each delivery here, and this plugin sends it, signed.

## What it does and does not do

- Provides `notify-channel.v1` ([contract](../../kigumi/spec/capabilities/notify-channel.v1/openapi.yml)) as the channel `webhook`. Its destinations are the catalog's `Webhook` entities (kind `Webhook`, group `notify.kigumi`), read with the plugin's token every 30 seconds; when the catalog cannot be asked, the last ones stay. The catalog may answer before it has read every source, such as while a git source still clones after a restart: such an answer takes no webhooks away, and until the catalog has answered completely once, the channel lists the webhooks it has so far.
- **Everything as code.** A team adds an endpoint with a pull request to the catalog; nothing in kigumi's config changes. Secrets are never written in the catalog: a `Webhook` names them, and the platform provides them in `secretsDir`, such as a mounted Kubernetes Secret or Vault agent's files.
- **A webhook is its owner's.** Only its owner group, and the groups it is shared with (`sharedWith`), may route to it. The hub routes no other group there, and this plugin refuses a delivery for any other group as well (`422 not_allowed`).
- **The platform decides where requests may go.** With `allowedUrls`, webhooks may name only those endpoints. Private, loopback and link-local addresses, such as a cloud's metadata service, are never reached unless an `allowedUrls` entry names them; the address is checked as the plugin connects, so a name that resolves elsewhere later cannot reach inside.
- Signs each request as [Standard Webhooks](https://www.standardwebhooks.com) do, so receivers verify it with any of their libraries, and deduplicate on `webhook-id`.
- HTTPS only, certificates checked; plain HTTP only to an endpoint on the same host. Redirects are never followed. `HTTPS_PROXY` is honoured, and then the proxy decides where requests may go.
- Sends once: a delivery the hub tries again after a lost answer is not sent again. Sent deliveries are remembered for a week in `sent.json` in its data directory (mode 0600).
- Shows what it sends: the hub's **Deliveries** page asks it (`preview`) for each request, its headers and body, without sending anything. The URL shows as its host only, and secrets by name.
- Shows how each webhook is doing on its catalog page (`entity-status.v1`): `Ready` says whether it can be sent to (`Configured`, or `SecretMissing`, `URLNotAllowed`, `Invalid`), read again at each change and every 30 seconds; `Delivering` how the last delivery went (`Delivered`, `EndpointFailing`, `RateLimited`, `Unreachable`, `Rejected`, `SecretMissing`, `URLNotAllowed`). Whoever may read the webhook sees them, so they name a secret but never its path, the URL or what the endpoint answered.
- Not a chat integration: the body is kigumi's own JSON. To post to a chat tool, point a webhook at a bridge or a workflow automation that reshapes it.

## Quick start

The platform installs the plugin, with the catalog loading the `Webhook` kind:

```yaml
plugins:
  - name: catalog
    config:
      extraKindSchemas: [./kigumi-plugins/notify-webhook/schemas, ./kigumi-plugins/notifications/schemas]
  - name: notifications
    run: ./kigumi-plugins/notifications/bin/notifications
  - name: notify-webhook
    run: ./kigumi-plugins/notify-webhook/bin/notify-webhook
    config:
      secretsDir: /run/secrets/kigumi-webhooks
      allowedUrls: [https://events.pagerduty.com/, https://hooks.example.com/]
```

A team declares its endpoint and routes to it, in the catalog:

```yaml
apiVersion: notify.kigumi/v1
kind: Webhook
metadata:
  name: dev-pager
  title: Dev on-call
spec:
  owner: dev
  url: https://events.pagerduty.com/x/kigumi
  signingSecret: dev-pager-signing        # a file in secretsDir
---
apiVersion: notify.kigumi/v1
kind: NotificationPolicy
metadata:
  name: dev
spec:
  group: dev
  routes:
    - to: webhook/dev-pager               # in the policy's namespace: default/dev-pager
      minSeverity: danger
```

## Webhook

| Field | Description |
|---|---|
| `spec.owner` | The group whose endpoint it is, such as `dev`. Required. |
| `spec.sharedWith` | Other groups whose policies may route here too. |
| `spec.url` | Where it posts: `https`, or `http` only to kigumi's host. Everyone who may read the entity sees it, so nothing that grants access: no credentials and no query. |
| `spec.urlSecret` | Instead of `url`: the name of a secret holding the URL, for a URL that is its own credential. Slack, Discord, Microsoft Teams and Google Chat issue such URLs, so theirs are refused in `url`. |
| `spec.signingSecret` | The name of a secret holding the signing secret: `whsec_` and base64, as Standard Webhooks writes them, or raw text of at least 16 bytes; one a line, to sign with each while rotating. Without it, requests are not signed. |
| `spec.tokenSecret` | The name of a secret holding a token, sent as `Authorization: Bearer`. |

A URL is visible wherever the entity is: on its catalog page and in the catalog's source. So a URL that grants access, with a token in its path or query, always goes in `urlSecret`; the entity then shows only the secret's name. To keep even an endpoint's host from most people, limit who may read the entity with the catalog's [`metadata.access`](../catalog/docs/reference.md).

`metadata.title` is what people see for it. Policies route to it as `webhook/<name>` in their own namespace, or `webhook/<namespace>/<name>`. A `Webhook` that breaks these rules is left out and logged; the others work. The catalog shows the same problems against the entity (`entity-validator.v1`), together with a URL outside `allowedUrls` and a named secret missing from `secretsDir` (its presence only), and `kigumi catalog validate --server` fails on them before a change merges.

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

| Field | Means |
|---|---|
| `webhook-id` | The delivery's id, the same on every try: deduplicate on it |
| `webhook-timestamp` | When this try was sent, in Unix seconds: refuse old ones (Standard Webhooks suggests five minutes) |
| `webhook-signature` | With `signingSecret`: `v1,` and the base64 HMAC-SHA256 of `<webhook-id>.<webhook-timestamp>.<body>`, one per secret, space-separated |
| `Authorization` | With `tokenSecret`: `Bearer <token>` |
| `data.notification` | As the sender wrote it: plain text, never markup. `body`, `url`, `topicTitle`, `labels` and `timestamps` only when there are some |
| `data.notification.timestamps` | The times the title and body mention, by name, in UTC: for machines. The title and body already have them written in `data.to.timezone` |
| `data.to.timezone` | The zone the title and body write times in: the group's `spec.profile.timezone`, else kigumi.yml's `timezone`. Only when the notification has `timestamps` |

### Verifying it

With a Standard Webhooks library, such as Python's `standardwebhooks`:

```python
from standardwebhooks.webhooks import Webhook
Webhook(secret).verify(request.body, request.headers)  # raises if forged or old
```

Or by hand: compute the HMAC-SHA256 of `id.timestamp.body` with the secret (the bytes after `whsec_`, base64-decoded), base64 it, and compare it in constant time with any `v1,` signature in the header.

### Rotating a secret

Put the new secret on a second line of the signing secret's file: each request is signed with both, so the receiver can switch whenever it likes. Then remove the old line. Secrets are read on every send, so nothing restarts.

## Answers

| The endpoint answers | The plugin answers the hub | The hub |
|---|---|---|
| `2xx` | `202`, with `HTTP <status>` and the start of the answer | Marks it sent |
| `429` | `429`, with its `Retry-After` (a minute without one) | Tries again then |
| `408`, `5xx`, or cannot be reached in `timeout` | `503`, with its `Retry-After` (30 seconds without one) | Tries again later, with backoff |
| A redirect | `422` | Marks it failed: point the webhook at where it goes |
| Another `4xx` | `422` | Marks it failed: fix the webhook, then **Try again** on **Deliveries** |

A webhook the catalog does not have is `422 unknown_destination`; until the catalog has answered once with every source read, one it has not listed may still come, so it is `503` with `Retry-After: 5` and the hub tries again. One the group may not use is `422 not_allowed`, and a URL outside `allowedUrls` `422`. A secret that cannot be read, or a private address no `allowedUrls` entry names, is `503`, so the delivery waits until it is fixed. Past `sendsPerMinute` for one webhook, `429`. Messages name a URL by its host only, never its path or a secret.

## Configuration

| Key | Default | Description |
|---|---|---|
| `secretsDir` | none | The directory of the secrets `Webhook` entities name, one file each, such as a mounted Kubernetes Secret. Read on every send, so secrets rotate in place. |
| `allowedUrls` | any public endpoint | When set, the only endpoints webhooks may name: URL prefixes, such as `https://events.pagerduty.com/`; a host may start with `*.` for its subdomains. Private, loopback and link-local addresses need an entry. |
| `timeout` | `10s` | The longest one request may take, as a Go duration from `1s` to `1m`. |
| `sendsPerMinute` | `60` | How many requests each webhook gets a minute, in bursts of as many (1 to 6000); the hub tries the rest again later. |

Until it is configured, deliveries are `503` and the hub keeps them for later.

## Metrics

The plugin serves [the SDK's metrics](../sdk/README.md#the-sdks-metrics) at `GET /_kigumi/metrics`, and no metrics of its own. Among them, as every notify-channel.v1 channel does, `notify_channel_deliveries_total` counts each delivery by result (`sent`, `duplicate`, `rate_limited`, `retry`, `rejected`) and `notify_channel_send_duration_seconds` how long sending to the webhook takes. Its posts are also `http_client_request_duration_seconds`, by the webhook's `server_address`.

## Development

```sh
make build
make test
```
