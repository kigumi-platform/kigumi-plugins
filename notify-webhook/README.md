# notify-webhook

Sends kigumi's notifications and events to other tools over HTTP, such as a pager, a chat bridge or an automation. Teams add their own endpoints in the catalog, and every request can be signed.

| You want to | Read |
|---|---|
| Send your team's notifications to an endpoint | [Quick start](#quick-start) |
| Send deployments, runs or catalog changes to an automation | [Event subscriptions](#event-subscriptions) |
| Write the endpoint that receives them | [Receiving webhooks](docs/receiving.md) |
| Decide where teams may send, and give them secrets | [For the platform team](#for-the-platform-team) |

The body is kigumi's own JSON. To post to a chat tool, send to a bridge or an automation that reshapes it.

## Quick start

1. **The platform team** installs the plugin, and lets the catalog load its kinds:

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

2. **A team** adds its endpoint to the catalog, and routes its notifications there:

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

3. **To check it,** open the webhook's page in the catalog. `Ready` shows whether it can be used, and `Delivering` how the last request went. **Notifications → Deliveries** has every request.

[Notification policies](../notifications/docs/routing.md#notification-policies) explains routes.

## Outgoing webhook

| Field | Description |
|---|---|
| `spec.owner` | Required. The group whose endpoint it is, such as `dev`. |
| `spec.sharedWith` | Other groups that may use it. |
| `spec.url` | Where it posts. `https`, or `http` only to kigumi's own host. |
| `spec.urlSecret` | Instead of `url`: the name of a [secret that holds the URL](#urls-that-grant-access). |
| `spec.signingSecret` | The name of the [signing secret](#signing-secret). Without it, requests aren't signed. |
| `spec.auth` | How to [sign in to the endpoint](#auth-and-tls), besides the signature. |
| `spec.tls` | A private CA, and a [client certificate](#auth-and-tls) for mTLS. |
| `spec.headers` | Up to 10 [headers of your own](#your-own-headers). |

`metadata.title` is the name people see.

**Who can use it:** only its owner and the groups in `sharedWith`. A request for any other group is refused.

**In a policy,** write `webhook/<name>` for one in the policy's namespace, or `webhook/<namespace>/<name>`.

**A webhook with a mistake** is left out and logged, and the others keep working. The catalog shows the problem on it. `kigumi catalog validate --server` finds it before you merge, together with a URL that isn't allowed or a secret that isn't there.

### URLs that grant access

Everyone who can read the entity sees its `url`. So if a URL is itself the credential, with a token in its path or query, put it in a secret and name that in `urlSecret`.

- **Always for Slack, Discord, Microsoft Teams and Google Chat.** Their webhook URLs are refused in `url`.
- **A query or credentials in `url`** are refused too.
- **To hide even the host,** limit who can read the entity with [`metadata.access`](../catalog/docs/reference.md) and your policies.

### Signing secret

The secret is `whsec_` and base64, as [Standard Webhooks](https://www.standardwebhooks.com) writes it, or plain text of at least 16 bytes. [Receiving webhooks](docs/receiving.md#check-the-signature) shows how to check a signature.

**To change it,** put the new secret on a second line of the file. Each request is then signed with both. Switch the receiver, then remove the old line. Nothing needs a restart.

### Your own headers

```yaml
spec:
  headers:
    - {name: X-Route, value: dev}
    - {name: X-Api-Key, valueSecret: events-api-key}    # for a value that grants access
```

You can't set `Content-Type`, `Content-Length`, `Host`, `User-Agent`, `Authorization`, `webhook-*` or `ce-*`, because kigumi does.

`Host` is refused for a reason: another one could reach a different site at an allowed address. Put the host the endpoint wants in the URL. If its certificate is your own, add your CA with `tls.caSecret`.

### Auth and TLS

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

| `auth.type` | Fields | Sends |
|---|---|---|
| `bearer` | `secret`, and `scheme` (default `Bearer`) | `Authorization: <scheme> <token>` |
| `basic` | `secret`, which holds `user:password` | `Authorization: Basic …` |
| `oauth2` | `tokenUrl`, `clientId`, `clientSecret`, and optional `scopes` and `audience` | A token from the client credentials grant, as `Bearer` |

With `oauth2`, the plugin signs in to the token endpoint with HTTP Basic. It keeps the token until 30 seconds before it expires, and gets a new one when the client secret changes.

Fields with `secret` in their name take the name of a secret, never its value. The secrets are always the owner's. A group the webhook is shared with can use them, but never names or changes them.

## Event subscriptions

An EventSubscription sends kigumi's events to an outgoing webhook, as [CloudEvents](https://cloudevents.io). An automation such as Argo Events can then react to a deployment, a run or a catalog change:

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
```

An event is sent only if the service account can read what it is about. The platform team must also allow events to leave kigumi. [Event subscriptions](docs/event-subscriptions.md) has the setup, every field, retries and the **Deliveries** tab.

## How the kinds connect

An arrow goes from the entity that has the field to the one it names. In the catalog, both entities show it as a relation.

<!-- kinds: Made from the schemas by `go test -run TestPluginDocs -update` in sdk/go/. Edit those, not this part. -->

```mermaid
flowchart TB
    eventsubscription_notify_kigumi("<b>EventSubscription</b>"):::plugin
    group("<b>Group</b>"):::core
    outgoingwebhook_notify_kigumi("<b>OutgoingWebhook</b>"):::plugin
    serviceaccount("<b>ServiceAccount</b>"):::signin

    eventsubscription_notify_kigumi -- "ownedBy" --> group
    eventsubscription_notify_kigumi -- "deliversTo" --> outgoingwebhook_notify_kigumi
    eventsubscription_notify_kigumi -- "deliversAs" --> serviceaccount
    outgoingwebhook_notify_kigumi -- "ownedBy<br/>sharedWith" --> group

    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

<!-- /kinds -->

## For the platform team

### Give teams secrets

Secrets are never in the catalog. An entity names them, and you put them in `secretsDir`, in a folder for each owner group:

```text
<secretsDir>/<namespace>/<group>/<name>
/run/secrets/kigumi-webhooks/default/dev/dev-pager-signing
```

Mount a Kubernetes Secret at each team's folder, or let Vault agent write there. Secrets are read for every request, so you can change them in place.

**A team can only name secrets in its own folder,** also for a webhook it shares. So a team can't send another team's token to its own endpoint.

### Decide where requests may go

- **`allowedUrls`** limits webhooks to the endpoints you list. Without it, any public endpoint is allowed.
- **Private addresses need an entry in `allowedUrls`.** This covers private, loopback and link-local addresses, such as a cloud's metadata service. The address is checked when the plugin connects, so a name that later points inside doesn't get through.
- **Only HTTPS,** with certificates checked. HTTP works only to the same host.
- **Redirects are never followed.**
- **With `HTTPS_PROXY`,** the proxy decides where requests may go.

### Limit what people see

The webhook's page names a missing secret, but never its path, the URL, or what the endpoint answered. In **Notifications → Deliveries**, a URL shows as its host only, and secrets by name.

## If a request fails

| The endpoint answers | What happens |
|---|---|
| `2xx` | Sent. |
| `429` | Tried again after its `Retry-After`, or a minute. |
| `408`, `5xx`, or nothing within `timeout` | Tried again after its `Retry-After`, or 30 seconds, and then less often. |
| A redirect | Failed. Use the URL it points to. |
| Another `4xx` | Failed. Fix the webhook, then select **Try again** in **Deliveries**. |

These don't reach the endpoint at all:

| Problem | What happens |
|---|---|
| The catalog has no such webhook, or the group may not use it | Failed. |
| The URL isn't in `allowedUrls` | Failed. |
| A secret can't be read, or the address is private and not in `allowedUrls` | Tried again, so it goes out once you fix it. |
| More than `sendsPerMinute` for one webhook | Tried again. |
| The plugin has no config yet, or the catalog is still starting | Tried again. |

[Retries](../notifications/docs/administration.md#retries) explains how often. A retry after a lost answer isn't sent twice: the plugin remembers what it sent for a week, in its [database](../../kigumi/docs/configuration/database.md).

While the database is down, the plugin sends nothing and notifications wait.

The webhook's page in the catalog shows two conditions:

| Condition | Reasons |
|---|---|
| `Ready`: can it be used | `Configured`, or `SecretMissing`, `URLNotAllowed`, `Invalid` |
| `Delivering`: how the last request went | `Delivered`, or `EndpointFailing`, `RateLimited`, `Unreachable`, `AuthFailed`, `Rejected`, `SecretMissing`, `URLNotAllowed` |

**Changes in the catalog** apply within 30 seconds. While the catalog can't be read, or has not read every source after a restart, the plugin keeps the webhooks it has.

## Audit events

The plugin records these in [kigumi's audit trail](../../kigumi/docs/audit-events.md), before it does them. If it can't, it refuses with `503 audit_unavailable`.

| Type | When |
|---|---|
| `notify-webhook.delivery.retry` | Someone tries a dead letter again on a subscription's **Deliveries** tab. |
| `notify-webhook.payload.read` | Someone opens **Details** there, which shows what was sent and answered. |

kigumi also records each time the plugin acts as a subscription's service account.

## Configuration

| Key | Default | Description |
|---|---|---|
| `secretsDir` | none | The directory with the [teams' secrets](#give-teams-secrets). |
| `allowedUrls` | any public endpoint | The only [endpoints webhooks may use](#decide-where-requests-may-go), as URL prefixes such as `https://events.pagerduty.com/`. A host can start with `*.` for its subdomains. |
| `timeout` | `10s` | How long one request may take, `1s` to `1m`. |
| `sendsPerMinute` | `60` | Requests to each webhook a minute, 1 to 6000. It can send that many at once. |
| `events` | | Options for [event subscriptions](docs/event-subscriptions.md). |
| `events.maxQueue` | `10000` | Events each subscription's queue holds, 100 to 1000000. When it is full, the oldest go. |
| `events.maxAge` | `24h` | How long an event may wait, `1m` to `168h`. Then it becomes a dead letter. |

## Metrics

| Metric | Means |
|---|---|
| `notify_webhook_event_deliveries_total` | Tries at events and resyncs, by `result`: `delivered`, `retried`, `dead_lettered`, `not_allowed` (the account can't read what it is about), `not_selected` |
| `notify_webhook_event_resyncs_total` | Resyncs queued, by `reason` |
| `notify_webhook_events_dropped_total` | Events dropped from full queues |
| `notify_webhook_event_queue_depth` | Events waiting, in every queue |
| `notify_webhook_event_queue_oldest_seconds` | How long the oldest waiting event has waited |
| `notify_webhook_event_dead_letters` | Dead letters kept |


**Alert when `notify_webhook_event_queue_oldest_seconds` grows.** It means an endpoint is failing.

Of [the SDK's metrics](../sdk/README.md#the-sdks-metrics), these are about webhooks:

- `notify_channel_deliveries_total` counts notifications by result: `sent`, `duplicate`, `rate_limited`, `retry` and `rejected`.
- `notify_channel_send_duration_seconds` is how long sending takes.
- `http_client_request_duration_seconds` has every request, by the webhook's `server_address`.

## Development

The plugin provides [`notify-channel.v1`](../../kigumi/spec/capabilities/notify-channel.v1/openapi.yml), as the channel `webhook`.

```sh
make build
make test
```
