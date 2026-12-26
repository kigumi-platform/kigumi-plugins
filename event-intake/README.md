# event-intake

Takes events into kigumi from your CI, deploy tools, test runners and incident tools. A finished build or a new deployment can then start a [Workflow](../workflows/docs/triggers.md#event-triggers), or go on to another tool with an [event subscription](../notify-webhook/README.md#event-subscriptions).

A tool can send events in two ways:

| The tool | Use |
|---|---|
| Can send a request you write, such as a CI job | A [CDEvent](https://cdevents.dev), as in the [quick start](#quick-start) |
| Only has its own webhooks, such as GitHub or a monitoring tool | An [incoming webhook](docs/incoming-webhooks.md) |

## Quick start

1. Add the plugin to `kigumi.yml`:

   ```yaml
   plugins:
     - name: event-intake
       run: /usr/local/bin/event-intake
   ```

2. Let the plugin read incoming webhooks, service accounts and groups. Skip this if your catalog is open:

   ```yaml
   apiVersion: rbac.kigumi/v1
   kind: RoleBinding
   metadata: { name: event-intake-reads-hooks }
   spec:
     role: plugin-reader          # catalog.entity.read
     plugins: [event-intake]
     resources: { types: [catalog-entity], kinds: [incomingwebhook.events.kigumi, serviceaccount, group] }
   ```

3. Give your CI a service account of the team's, and grant it `cdevents.event.create` on the team's entities:

   ```yaml
   apiVersion: rbac.kigumi/v1
   kind: Policy
   metadata: { name: dev-ci-events }
   spec:
     rules:
       - effect: allow
         subjects: [serviceaccount:default/dev-ci]
         permissions: [cdevents.event.create, catalog.entity.read]
         resources: { types: [catalog-entity] }
         when: ownerDepth >= 0      # what the account's own group owns
   ```

4. Send an event from the CI job, with the account's token. This can be an [API token](../auth-token/README.md), or the [CI job's own token](../auth-token/docs/ci-tokens.md) exchanged for one:

   ```sh
   curl -sf https://kigumi.example.com/api/_cap/cdevents.v1/events \
     -H "Authorization: Bearer $KIGUMI_TOKEN" -H 'Content-Type: application/json' -d '{
       "context": {"specversion": "0.4.1", "id": "'"$CI_PIPELINE_ID"'", "source": "/gitlab/acme",
                   "type": "dev.cdevents.pipelinerun.finished.0.2.0", "timestamp": "'"$(date -u +%FT%TZ)"'"},
       "subject": {"id": "'"$CI_PIPELINE_ID"'", "type": "pipelineRun",
                   "content": {"pipelineName": "build", "outcome": "success", "url": "'"$CI_PIPELINE_URL"'"}},
       "customData": {"kigumiEntity": "component:default/receipts"}
     }'
   ```

   The answer `202` means it was taken. [Events](../guides/events.md) has ready-made requests for GitHub Actions, GitHub webhooks and Argo Events.

## Who can send what

- **The sender needs `cdevents.event.create`** on the entity the event is about. So a team's CI can only send events about the team's entities.
- **The sender must be able to read the entity** (`catalog.entity.read`). If it can't, the answer is the same as for an entity that isn't there.

| Permission, on the entity | Who needs it |
|---|---|
| `cdevents.event.create` | The service accounts that tools send with. |
| `cdevents.event.read` | Whoever reads the events: the workflows plugin, and the accounts of event subscriptions. |

### In the audit trail

| Type | When |
|---|---|
| `cdevents.event.create` | Events were sent. It has the events taken, and how many were refused and why. |
| `cdevents.webhook.refuse` | An incoming webhook refused requests: at most one a minute for each webhook and address, from each replica of the plugin. |
| `event-intake.payload.read` | Someone opened **Details** of a request to an incoming webhook. |

Requests to an incoming webhook are recorded as its service account.

## Events

| CDEvents type | Published as |
|---|---|
| `dev.cdevents.pipelinerun.finished.*` | `cdevents.pipelinerun.finished.v1` |
| `dev.cdevents.taskrun.finished.*` | `cdevents.taskrun.finished.v1` |
| `dev.cdevents.change.merged.*` | `cdevents.change.merged.v1` |
| `dev.cdevents.artifact.published.*` | `cdevents.artifact.published.v1` |
| `dev.cdevents.service.deployed.*` | `cdevents.service.deployed.v1` |
| `dev.cdevents.testsuiterun.finished.*` | `cdevents.testsuiterun.finished.v1` |
| `dev.cdevents.incident.detected.*` | `cdevents.incident.detected.v1` |
| `dev.cdevents.incident.resolved.*` | `cdevents.incident.resolved.v1` |

Other types are refused, also custom ones (`dev.cdeventsx.*`). Spec versions 0.3, 0.4 and 0.5 are taken.

Send events to `/api/_cap/cdevents.v1/events` as plain JSON, or as CloudEvents in binary, structured or batch mode. A batch can have 100 events.

**What a subscriber gets:** the entity as the subject, and the CDEvent's context and subject. These fields are ready to use: `outcome`, `name`, `url`, `repository`, `artifactId`, `environment` and `description`. `sentBy` is the account that sent it, and `via` the IncomingWebhook it came through, if any.

**The same event twice** is one event. An event is the same if the `source`, `id`, type, sender, incoming webhook and entity are, within a day.

**Events are kept for a day,** for subscribers that missed some (`listEvents`). There is no longer history, and no page that shows them.

## Which entity an event is about

The first of these that applies:

1. **The entity it names,** in `customData.kigumiEntity`, or in a CloudEvent's `kigumientity` extension. A short name such as `receipts` means a component.
2. **The Repository with its repository URL,** such as `https://github.com/acme/receipts`.
3. **The oci Repository of its artifact,** from a purl such as `pkg:oci/receipts@sha256:…?repository_url=ghcr.io/acme/receipts` or `pkg:docker/acme/receipts@1.2`.
4. **A rule** in the configuration, for tools that can't name the entity:

   ```yaml
   rules:
     - when: "type == 'cdevents.pipelinerun.finished.v1'"
       entity: "'component:default/' + event.subject.content.pipelineName"
   ```

If nothing applies, the event is `unmatched`. It is also `unmatched` if it names an entity that the sender can't read, or if two Repositories have the URL. Name the entity then.

## Answers

| Answer | Means | Do this |
|---|---|---|
| `202`, `accepted` | Taken. | Nothing. |
| `200`, `duplicate` | Sent before. | Nothing. |
| `400`, `invalid` | Not a CDEvent, or larger than 16 KiB with what kigumi adds. | Fix the event. |
| `400`, `too_old` | Its timestamp is more than a day old, or more than 5 minutes ahead. | Fix the timestamp. |
| `403`, `forbidden` | The sender has no `cdevents.event.create` on the entity. | Ask for the grant. |
| `413` | Larger than `maxBodyBytes`, or more than 100 events. | Send fewer. |
| `422`, `unmatched` | About no entity the sender can read. | [Name the entity](#which-entity-an-event-is-about). |
| `422`, `unsupported_type` | A type that isn't taken. | Send another type. |
| `429` | The sender is over `rateLimit.eventsPerMinute`, or its events use a quarter of `maxKeptBytes`. | Try again after `Retry-After`. |
| `503` | Events can't be checked or kept now, or all of `maxKeptBytes` is used. | Try again after `Retry-After`. |

**A batch** gets `200`, with each event's status in `results`, in order.

**An event you got `202` for isn't lost.** It is on disk before the answer. If kigumi is down, it is published later, in order.

## Configuration

| Option | Default | What it does |
|---|---|---|
| `maxBodyBytes` | `1048576` | The largest request taken, 64 KiB to 10 MiB. |
| `maxKeptBytes` | `268435456` | About how much memory the last day's events can take, 16 MiB to 16 GiB, and up to twice that on disk. One sender can use a quarter. |
| `rateLimit` | | How many events each sender can send. |
| `rateLimit.eventsPerMinute` | `600` | Events a minute for each service account or plugin, 1 to 100000. A larger batch is taken if the sender sent nothing for a minute. |
| `secretsDir` | none | The directory with [incoming webhooks' secrets](docs/incoming-webhooks.md#secrets). Without it, they take no requests. |
| `rules` | none | Up to 50 [rules](#which-entity-an-event-is-about) for events that don't name their entity. The first that gives one is used. |
| `rules[].when` | always | A CEL condition on `event` (the CDEvent as sent) and `type` (the type it is published as). |
| `rules[].entity` | | Required. A CEL expression that gives the entity's ref. |

## Data

In its [database](../../kigumi/docs/configuration/database.md), the plugin keeps:

- **The last day's events,** and which of them kigumi has. The rest are published when the plugin starts.
- **The latest requests** to each incoming webhook, and how the last one went.

While the database is down, senders get `503` and should try again.

See [Backing up the plugins](../guides/backup.md).

## Metrics

| Metric | Type | Labels | What it counts |
|---|---|---|---|
| `event_intake_events_received_total` | counter | `status` | Events sent to the plugin, by status: `accepted`, `duplicate`, `unmatched`, `forbidden`, `invalid`, `unsupported_type` or `too_old`. |
| `event_intake_events_published_total` | counter | `type` | Events core took from the plugin, by type. |
| `event_intake_events_skipped_total` | counter | `type` | Events core refused, by type. They are kept for `listEvents` but not published; the log has why. |
| `event_intake_webhook_requests_total` | counter | `result` | Requests to incoming webhooks, by result: `taken`, `filtered`, `refused`, `map_failed`, `forbidden` or `unavailable`. |
| `event_intake_kept_bytes` | gauge | | About how many bytes the events kept take, of `maxKeptBytes`. |
| `event_intake_publish_backlog` | gauge | | Events taken and not yet published to core. A backlog that grows means core can't take them. |

## Development

```sh
make build   # bin/event-intake and bin/plugin.yml
make test
```

The plugin provides [`cdevents.v1`](../../kigumi/spec/capabilities/cdevents.v1/openapi.yml).
