# Event subscriptions

An EventSubscription sends kigumi's events to one of your team's [outgoing webhooks](../README.md#outgoing-webhook), such as each deployment of your components.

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

## Set it up

1. **The platform team** lets the plugin send events out, in `kigumi.yml`:

   ```yaml
   plugins:
     - name: notify-webhook
       exportEvents: true             # events may leave kigumi
       assumeServiceAccounts: true    # it may act as accounts that name it
   ```

2. **Your team** makes a service account with `assumableBy: [notify-webhook]`. Grant it the permissions to read what the events are about.
3. **Add the EventSubscription** to the catalog.
4. **Look at its page.** `Ready` shows what is missing, and the **Deliveries** tab what was sent.

`kigumi plugins events` lists the event types you can use. They are marked `export`.

## Fields

| Field | Description |
|---|---|
| `spec.owner` | Required. The group whose subscription it is. |
| `spec.webhook` | Required. The outgoing webhook to send to. The owner must be allowed to use it. |
| `spec.serviceAccount` | Required. The service account to send as. It must be the owner's, and name this plugin in `assumableBy`. |
| `spec.types` | Required. Up to 32 event types, such as `catalog.entity.changed.v1`, or prefixes such as `deployment-source.*`. |
| `spec.entities` | Only events about these entities: a [selector](../../../kigumi/docs/catalog-entities.md#entity-selectors). |
| `spec.include` | `hint` (default) sends the event as published. `entity` adds the entity, as the service account reads it. |
| `spec.suspend` | `true` stops sending, and drops events meanwhile. When you resume, the receiver gets a [resync](#resyncs). |
| `spec.headers` | Up to 10 headers, such as one the receiver routes on. Values only: secrets belong in the outgoing webhook. |

If the outgoing webhook sets the same header, its value is sent, and `Ready` shows `HeaderTaken`.

## What may leave kigumi

An event is sent only when all of these allow it:

1. **`kigumi.yml`** has both settings above.
2. **The event type** may leave kigumi. The contract or plugin that owns the type decides this, and names the permission needed to see it, such as `deployment-source.history.read`.
3. **The service account** has that permission on what the event is about.

kigumi checks the third for each event. A grant you take away stops events within 30 seconds.

**Refs the account can't read** (`catalog.entity.read`) are left out of the event. **Without a permission plugin,** nothing is sent.

## What the receiver gets

The same [signed request](receiving.md) as for a notification, with a [CloudEvent](https://cloudevents.io) in structured mode as its body:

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

**Skip an `id` you have handled.** It is the same as `webhook-id`, the same on every try, and different for each subscription.

**Treat an event as a hint to read again.** It isn't the whole truth. A receiver that needs the latest state reads it from kigumi's API.

### Resyncs

Events can be missed, such as when kigumi restarts or a queue is full. The receiver then gets an event of type `<plugin>.resync.v1`, such as `notify-webhook.resync.v1`. **When it comes, read again everything you keep.**

`data.reason` tells why:

| Reason | What happened |
|---|---|
| `gap` | kigumi may have missed some, such as after a restart. |
| `overflow` | The queue was full, and its oldest events were dropped. |
| `bulk` | One change touched many entities. |
| `start` | The subscription is new. |
| `resume` | It was suspended. |

## If an event can't be sent

Each subscription has its own queue on disk, and sends in order.

| What happens | Then |
|---|---|
| The endpoint answers `408`, `429` or `5xx`, or doesn't answer | It is tried again, after 1 second at first and up to 5 minutes later. A `Retry-After` counts. The events behind it wait. |
| It answers another `4xx`, or a redirect | It becomes a **dead letter**, and the next event goes. |
| An event waited longer than `events.maxAge` | The same. |
| The outgoing webhook or the account can't be used, or permissions can't be checked | Events wait. |
| The queue has `events.maxQueue` events | The oldest are dropped, and a resync goes first. |

### The Deliveries tab

The subscription's page lists its last 200 events, and dead letters of the last 7 days, with what the endpoint answered. **Details** shows the whole request and answer for the latest 50 and for every dead letter.

| Permission, on the subscription | Lets you |
|---|---|
| `notify-webhook.delivery.read` | See the tab: event types, subjects, results and statuses. |
| `notify-webhook.payload.read` | Also open **Details**. |
| `notify-webhook.delivery.manage` | Also **Try again** on a dead letter. It goes to the end of the queue. |

Each includes the ones above it.

> [!WARNING]
> `notify-webhook.payload.read` shows events as the service account reads them. That can be more than the person may read, so grant it only to the account's owners.

In **Details**, `Authorization`, `webhook-signature` and headers from secrets show as `…`. A URL from `urlSecret` shows as its host. Bodies are cut at 16 KiB.

### Conditions

| Condition | Reasons |
|---|---|
| `Ready` | `Configured`, `HeaderTaken`, or what stops it: `Suspended`, `Invalid`, `WebhookMissing`, `WebhookNotAllowed`, `AccountNotAssumable`, `AccountNotOwned`, `TypeNotExportable`, `ExportNotAllowed` |
| `Delivering` | `Delivered`, `DeadLettered`, `PermissionUnavailable`, `AccountNotAssumable`, `AccountNotOwned`, or a reason of the [outgoing webhook](../README.md#if-a-request-fails) |

## Argo Events

Point an outgoing webhook at an Argo Events [webhook EventSource](https://argoproj.github.io/argo-events/eventsources/setup/webhook/). In its Sensor, filter on `body.type` and `body.subject`.

To make sure requests are from kigumi, do one of these:

- Check `webhook-signature` in front of it.
- Give the outgoing webhook `auth: {type: bearer, bearer: {secret: …}}`, with the token the EventSource checks as `authSecret`.

## More than one replica

One replica of the plugin sends events at a time, so they stay in order. With [PostgreSQL](../../../kigumi/docs/configuration/database.md), another takes over when it stops, or within 30 seconds of a crash. An event being sent at that moment can arrive twice, with the same `webhook-id`.
