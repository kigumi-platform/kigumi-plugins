# notify-webhook

kigumi's webhook channel. Teams declare their endpoints as `OutgoingWebhook` entities in the catalog, such as an incident tool, a chat bridge or an automation, and route their notifications there with a [NotificationPolicy](../notifications/docs/routing.md#notification-policies). The [notifications](../notifications/README.md) hub hands each delivery here, and this plugin sends it, signed.

Teams can also send kigumi's events to an outgoing webhook, as CloudEvents, with an [EventSubscription](#event-subscriptions): an automation such as Argo Events then reacts to a deployment, a run or a catalog change.

## What it does and does not do

- Provides `notify-channel.v1` ([contract](../../kigumi/spec/capabilities/notify-channel.v1/openapi.yml)) as the channel `webhook`. Its destinations are the catalog's `OutgoingWebhook` entities (kind `OutgoingWebhook`, group `notify.kigumi`), read with the plugin's token every 30 seconds; when the catalog cannot be asked, the last ones stay. The catalog may answer before it has read every source, such as while a git source still clones after a restart: such an answer takes no webhooks away, and until the catalog has answered completely once, the channel lists the webhooks it has so far.
- **Everything as code.** A team adds an endpoint with a pull request to the catalog; nothing in kigumi's config changes. Secrets are never written in the catalog: an `OutgoingWebhook` names them, and the platform provides them in `secretsDir`, such as a mounted Kubernetes Secret or Vault agent's files.
- **A team's secrets are its own.** Each owner group has a folder in `secretsDir`, `<namespace>/<group>/`, and an `OutgoingWebhook` names secrets in its owner's folder only, also when it is shared. A team can't point another team's token at its own endpoint.
- **A webhook is its owner's.** Only its owner group, and the groups it is shared with (`sharedWith`), may route to it. The hub routes no other group there, and this plugin refuses a delivery for any other group as well (`422 not_allowed`).
- **The platform decides where requests may go.** With `allowedUrls`, webhooks may name only those endpoints. Private, loopback and link-local addresses, such as a cloud's metadata service, are never reached unless an `allowedUrls` entry names them; the address is checked as the plugin connects, so a name that resolves elsewhere later cannot reach inside.
- Signs each request as [Standard Webhooks](https://www.standardwebhooks.com) do, so receivers verify it with any of their libraries, and deduplicate on `webhook-id`.
- HTTPS only, certificates checked; plain HTTP only to an endpoint on the same host. Redirects are never followed. `HTTPS_PROXY` is honoured, and then the proxy decides where requests may go.
- Sends once: a delivery the hub tries again after a lost answer is not sent again. Sent deliveries are remembered for a week in `sent.json` in its data directory (mode 0600).
- Shows what it sends: the hub's **Deliveries** page asks it (`preview`) for each request, its headers and body, without sending anything. The URL shows as its host only, and secrets by name.
- Shows how each webhook is doing on its catalog page (`entity-status.v1`): `Ready` says whether it can be sent to (`Configured`, or `SecretMissing`, `URLNotAllowed`, `Invalid`), read again at each change and every 30 seconds; `Delivering` how the last delivery went (`Delivered`, `EndpointFailing`, `RateLimited`, `Unreachable`, `AuthFailed`, `Rejected`, `SecretMissing`, `URLNotAllowed`). Whoever may read the webhook sees them, so they name a secret but never its path, the URL or what the endpoint answered.
- Not a chat integration: the body is kigumi's own JSON. To post to a chat tool, point a webhook at a bridge or a workflow automation that reshapes it.

## Quick start

The platform installs the plugin, with the catalog loading the `OutgoingWebhook` kind:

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
kind: OutgoingWebhook
metadata:
  name: dev-pager
  title: Dev on-call
spec:
  owner: dev
  url: https://events.pagerduty.com/x/kigumi
  signingSecret: dev-pager-signing        # secretsDir/default/dev/dev-pager-signing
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

## Outgoing webhook

| Field | Description |
|---|---|
| `spec.owner` | The group whose endpoint it is, such as `dev`. Required. |
| `spec.sharedWith` | Other groups whose policies may route here too. |
| `spec.url` | Where it posts: `https`, or `http` only to kigumi's host. Everyone who may read the entity sees it, so nothing that grants access: no credentials and no query. |
| `spec.urlSecret` | Instead of `url`: the name of a secret holding the URL, for a URL that is its own credential. Slack, Discord, Microsoft Teams and Google Chat issue such URLs, so theirs are refused in `url`. |
| `spec.signingSecret` | The name of a secret holding the signing secret: `whsec_` and base64, as Standard Webhooks writes them, or raw text of at least 16 bytes; one a line, to sign with each while rotating. Without it, requests are not signed. |
| `spec.auth` | How the endpoint knows the request is kigumi's, besides the signature: a `type` and its block. See [Auth and TLS](#auth-and-tls). |
| `spec.tls` | A private CA to trust, and a client certificate for mTLS. See [Auth and TLS](#auth-and-tls). |
| `spec.headers` | Up to 10 more headers sent with every request: `{name, value}`, or `{name, valueSecret}` for a value that grants access, such as an API key. Not `Content-Type`, `Content-Length`, `Host`, `User-Agent`, `Authorization`, `webhook-*` or `ce-*`: kigumi sets those. |

A URL is visible wherever the entity is: on its catalog page and in the catalog's source. So a URL that grants access, with a token in its path or query, always goes in `urlSecret`; the entity then shows only the secret's name. To keep even an endpoint's host from most people, limit who may read the entity with the catalog's [`metadata.access`](../catalog/docs/reference.md).

`metadata.title` is what people see for it. Policies route to it as `webhook/<name>` in their own namespace, or `webhook/<namespace>/<name>`. An `OutgoingWebhook` that breaks these rules is left out and logged; the others work. The catalog shows the same problems against the entity (`entity-validator.v1`), together with a URL outside `allowedUrls` and a named secret missing from the owner's folder of `secretsDir` (its presence only), and `kigumi catalog validate --server` fails on them before a change merges.


### Auth and TLS

The endpoint's owner holds its credentials: every secret below is in the owner's folder of `secretsDir`, and a group the outgoing webhook is shared with, or a subscription, never names one.

```yaml
spec:
  url: https://events.internal.example.com/kigumi
  auth:
    type: oauth2                          # or bearer, basic
    oauth2:
      tokenUrl: https://login.example.com/oauth2/token   # in allowedUrls too
      clientId: kigumi-events
      clientSecret: events-client-secret
      scopes: [events.write]
  tls:
    caSecret: internal-ca                 # PEM: trusted besides the system's
    clientCertSecret: kigumi-client-cert  # PEM, for mTLS
    clientKeySecret: kigumi-client-key
```

| `auth.type` | Its block | Sends |
|---|---|---|
| `bearer` | `secret`, and `scheme` (default `Bearer`) | `Authorization: <scheme> <token>`, such as `Token abc` |
| `basic` | `secret`, holding `user:password` | `Authorization: Basic …` |
| `oauth2` | `tokenUrl`, `clientId`, `clientSecret`, and optional `scopes` and `audience` | A token from the client credentials grant, sent as `Bearer`. The client authenticates with HTTP Basic. The token is kept until 30 seconds before it expires, and a new one is got when the client secret changes. |

An API key in a header of the endpoint's own goes in `spec.headers` with `valueSecret`.

**Host can't be set.** `allowedUrls` and the guard on private addresses check the URL's host; another `Host` header would reach a different site on an allowed address. Write the host the endpoint wants in the URL, and add a private CA with `tls.caSecret` when its certificate is your own.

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
| `Authorization` | With `auth`: `<scheme> <token>`, `Basic …`, or the OAuth2 token as `Bearer <token>` |
| Your own | Each of `spec.headers`, as written or from its secret |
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

## Event subscriptions

A team sends the events it cares about to one of its outgoing webhooks:

```yaml
apiVersion: notify.kigumi/v1
kind: EventSubscription
metadata:
  name: dev-argo
spec:
  owner: dev
  webhook: dev-argo-events               # an outgoing webhook dev may use
  serviceAccount: dev-events             # dev's, with assumableBy: [notify-webhook]
  types: [deployment-source.*, workflow.run.changed.v1]
  entities:                              # optional: only these
    kinds: [component]
  include: hint                          # or entity: the entity too
  headers:                               # optional: values only
    - { name: X-Route, value: dev-deploys }
```

| Field | Description |
|---|---|
| `spec.owner` | The group whose subscription it is. Required. |
| `spec.webhook` | The outgoing webhook it sends to; the owner must be allowed to use it. Required. |
| `spec.serviceAccount` | The service account it sends as: the owner's, naming this plugin in `assumableBy`. Each event is sent only when it may read what the event is about. Required. |
| `spec.types` | Event types, such as `catalog.entity.changed.v1`, or prefixes such as `deployment-source.*`. Only types that may leave kigumi are sent: `kigumi plugins events` lists them, marked `export`. Required. |
| `spec.entities` | A [selector](../catalog/docs/reference.md#search-and-selectors) of the entities whose events it takes. |
| `spec.include` | `hint` (default) sends the event as published; `entity` also sends the entity, as the account reads it. |
| `spec.suspend` | `true` stops sending; events are not kept. On resume, the receiver is sent a resync. |
| `spec.headers` | Up to 10 more headers sent with its events, such as one the receiver routes on: `{name, value}`, values only. Secrets and auth belong in the outgoing webhook. A header the outgoing webhook sets itself keeps the outgoing webhook's value, and the subscription's `Ready` warns (`HeaderTaken`). |

### Who may see what

Events leave kigumi only when all of these allow it:

1. **kigumi.yml** names the plugin in `plugins[].exportEvents`, and its service accounts in `assumeServiceAccounts`. Without both, nothing is sent, and the subscription's `Ready` says so.
2. **The event type** is declared exportable by its contract or plugin: what it is about, and the permission needed to see it (such as `deployment-source.history.read`).
3. **The account** holds that permission on what the event is about, checked as each event is sent: a grant taken away stops the next event. Refs in the event it can't read (`catalog.entity.read`) are left out. Without a permission provider nothing is sent.

Core audits each time the plugin acts as an account. The subscription's catalog page shows its `Ready` condition (`Configured`, `Suspended`, `Invalid`, `WebhookMissing`, `WebhookNotAllowed`, `AccountNotAssumable`, `AccountNotOwned`, `TypeNotExportable`, `ExportNotAllowed`, `HeaderTaken`) and `Delivering` (`Delivered`, `EndpointFailing`, `DeadLettered`, `PermissionUnavailable`, and the outgoing webhook's own reasons).

### The request

The same signed request as a notification, with a [CloudEvent](https://cloudevents.io) in structured mode as its body:

```http
POST /events HTTP/1.1
Content-Type: application/cloudevents+json
webhook-id: 3b9f…
webhook-signature: v1,<base64 HMAC-SHA256>

{
  "specversion": "1.0",
  "id": "3b9f…",
  "type": "deployment-source.deployment.changed.v1",
  "source": "https://kigumi.example.com/plugins/deployments-argocd",
  "subject": "component:default/receipts",
  "time": "2026-12-24T03:40:00Z",
  "datacontenttype": "application/json",
  "kigumisubscription": "eventsubscription.notify.kigumi:default/dev-argo",
  "data": { … as the publisher wrote it, or {"data": …, "entity": …} with include: entity }
}
```

`id` and `webhook-id` are the same on every try, and differ for each subscription: deduplicate on them. Events are a hint to read again, not the whole truth: receivers that need the latest state read it from kigumi's API.

### Resyncs

Sometimes events are missed: core restarted, a queue was full, or a change touched many entities at once. The receiver is then sent `<plugin>.resync.v1` (such as `notify-webhook.resync.v1`) with `data.reason`: `gap`, `overflow`, `bulk`, `start` or `resume`. On a resync, read again everything you keep.

### Sending

Each subscription has its own queue in the data directory, sent in order. An answer the endpoint may change its mind about (`408`, `429`, `5xx`, or none) is tried again with backoff from 1 second to 5 minutes, honouring `Retry-After`, holding the events after it. Another `4xx`, or an event older than `events.maxAge`, becomes a **dead letter**, and the next event goes. A full queue (`events.maxQueue`) drops its oldest events and sends a resync first.

The subscription's **Deliveries** tab shows its last 200 events and dead letters of the last 7 days, with what the endpoint answered. **Details** shows the latest 50 and every dead letter in full: the URL, the request's headers and body, and the response's status, headers, body and time. `Authorization`, `webhook-signature` and headers from secrets show as `…`, a URL from `urlSecret` as its host, and bodies are cut at 16 KiB.

| Permission, on the subscription | Lets one |
|---|---|
| `notify-webhook.delivery.read` | See the tab: event types, subjects, results and statuses |
| `notify-webhook.payload.read` | Also see **Details**. The body is the event as the subscription's account reads it, which can be more than the viewer may read, so grant it to the account's owners |
| `notify-webhook.delivery.manage` | Also **Try again** on a dead letter, which queues it at the end |

### Argo Events

Point an outgoing webhook at an Argo Events [webhook EventSource](https://argoproj.github.io/argo-events/eventsources/setup/webhook/), and filter in its Sensor on `body.type` and `body.subject`. Verify `webhook-signature` in front of it, or give the outgoing webhook `auth: {type: bearer, bearer: {secret: …}}` with the token the EventSource checks as `authSecret`.

### More than one replica

One plugin process sends each subscription's events. The queue is behind one small API (`queue.go`), so with kigumi's planned shared store it moves to Redis Streams or PostgreSQL, and one replica holds each subscription's lease.

## Answers

| The endpoint answers | The plugin answers the hub | The hub |
|---|---|---|
| `2xx` | `202`, with `HTTP <status>` and the start of the answer | Marks it sent |
| `429` | `429`, with its `Retry-After` (a minute without one) | Tries again then |
| `408`, `5xx`, or cannot be reached in `timeout` | `503`, with its `Retry-After` (30 seconds without one) | Tries again later, with backoff |
| A redirect | `422` | Marks it failed: point the webhook at where it goes |
| Another `4xx` | `422` | Marks it failed: fix the webhook, then **Try again** on **Deliveries** |

A webhook the catalog does not have is `422 unknown_destination`; until the catalog has answered once with every source read, one it has not listed may still come, so it is `503` with `Retry-After: 5` and the hub tries again. One the group may not use is `422 not_allowed`, and a URL outside `allowedUrls` `422`. A secret that cannot be read, or a private address no `allowedUrls` entry names, is `503`, so the delivery waits until it is fixed. Past `sendsPerMinute` for one webhook, `429`. Messages name a URL by its host only, never its path or a secret.

## Audit events

The plugin records in core's audit trail (see core's `docs/audit-events.md`) what people do with event subscriptions' deliveries, before it is done: when the trail can't take the event, the request is answered 503 `audit_unavailable`. Core records each time the plugin acts as a subscription's service account.

| Type | When |
|---|---|
| `notify-webhook.delivery.retry` | Someone tries a dead letter again on a subscription's Deliveries tab |
| `notify-webhook.payload.read` | Someone opens **Details** on a delivery: what was sent and got back |

## Configuration

| Key | Default | Description |
|---|---|---|
| `secretsDir` | none | The directory of the secrets `OutgoingWebhook` entities name: a folder per owner group, `<namespace>/<group>/<name>`, such as `default/dev/dev-pager-signing`. Mount a Kubernetes Secret per team at its folder, or have Vault agent write there. Read on every send, so secrets rotate in place. |
| `allowedUrls` | any public endpoint | When set, the only endpoints webhooks may name: URL prefixes, such as `https://events.pagerduty.com/`; a host may start with `*.` for its subdomains. Private, loopback and link-local addresses need an entry. |
| `timeout` | `10s` | The longest one request may take, as a Go duration from `1s` to `1m`. |
| `sendsPerMinute` | `60` | How many requests each webhook gets a minute, in bursts of as many (1 to 6000); the hub tries the rest again later. |
| `events` | | [Event subscriptions](#event-subscriptions), which also need `plugins[].exportEvents` in kigumi.yml. |
| `events.maxQueue` | `10000` | How many events each subscription's queue holds (100 to 1000000); past it the oldest go, and the receiver is sent a resync. |
| `events.maxAge` | `24h` | How long an event may wait to be sent, as a Go duration from `1m` to `168h`; past it, it is dead-lettered. |

Until it is configured, deliveries are `503` and the hub keeps them for later.

## Metrics

The plugin serves [the SDK's metrics](../sdk/README.md#the-sdks-metrics) at `GET /_kigumi/metrics`, and its own about events:

| Metric | Means |
|---|---|
| `notify_webhook_event_deliveries_total` | Tries at events and resyncs, by `result`: `delivered`, `retried`, `dead_lettered`, `not_allowed` (the account can't read what it is about) or `not_selected` |
| `notify_webhook_event_resyncs_total` | Resyncs queued, by `reason` |
| `notify_webhook_events_dropped_total` | Events dropped from full queues |
| `notify_webhook_event_queue_depth` | Events waiting, in every queue |
| `notify_webhook_event_queue_oldest_seconds` | How long the oldest waiting event has waited |
| `notify_webhook_event_dead_letters` | Dead letters kept |

Alert on `event_queue_oldest_seconds` growing: an endpoint is failing. Among the SDK's metrics, as every notify-channel.v1 channel does, `notify_channel_deliveries_total` counts each delivery by result (`sent`, `duplicate`, `rate_limited`, `retry`, `rejected`) and `notify_channel_send_duration_seconds` how long sending to the webhook takes. Its posts are also `http_client_request_duration_seconds`, by the webhook's `server_address`.

## Development

```sh
make build
make test
```
