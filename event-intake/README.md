# event-intake

Takes delivery events into kigumi from the tools around it: CI, deploy tools, test runners and incident tools. It provides [`cdevents.v1`](../../kigumi/spec/capabilities/cdevents.v1/openapi.yml): events come in as [CDEvents](https://cdevents.dev), each is tied to the catalog entity it is about, and published as one of eight `cdevents.*` types. Workflows' triggers and teams' [event subscriptions](../notify-webhook/README.md#event-subscriptions) react to them, from any tool alike.

## What it does and does not do

- **Takes CDEvents** at `/api/_cap/cdevents.v1/events`, in every CloudEvents mode (binary, structured, batch), or as plain JSON.
- **Ties each event to an entity, as the sender.** The sender reads the entity itself, so a tool never learns of an entity its account can't see.
- **Checks who may send.** The sender needs `cdevents.event.create` on the entity: a team's CI speaks only for the team's entities.
- **Drops duplicates** by the event's `source` and `id`, for a day.
- **Never loses an accepted event.** It is on disk before the answer, and published to core in order once core is back.
- **Keeps a day of events** for subscribers that missed some (`listEvents`).
- **Does not** keep a history of events beyond a day, or show them on a page. It doesn't take other CDEvents types, or custom ones (`dev.cdeventsx.*`).

## Quick start

1. Add the plugin to `kigumi.yml`:

   ```yaml
   plugins:
     - name: event-intake
       run: /usr/local/bin/event-intake
   ```

2. Give your CI a service account of the team's, and grant it `cdevents.event.create` on the team's entities:

   ```yaml
   apiVersion: rbac.kigumi/v1
   kind: Policy
   metadata: { name: dev-ci-events }
   spec:
     subjects: [serviceaccount:default/dev-ci]
     rules:
       - permissions: [cdevents.event.create, catalog.entity.read]
         entities: { owners: [group:default/dev] }
   ```

3. Send an event from the CI job, with the account's token (an API token, or a CI job's token exchanged for one):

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

Spec versions 0.3, 0.4 and 0.5 are taken. An event's subject is the entity; its data keeps the CDEvent's context and subject, and the fields most readers want: `outcome`, `name`, `url`, `repository`, `artifactId`, `environment` and `description`, and `sentBy`, the account that sent it. All are exportable, to whoever holds `cdevents.event.read` on the entity.

## Matching

An event is about the first of these that the sender can read:

1. **The entity it names**: `customData.kigumiEntity`, or a CloudEvent's `kigumientity` extension. A short ref such as `receipts` means a component.
2. **The Repository of its repository URL**, such as a change merged in `https://github.com/acme/receipts`.
3. **The oci Repository of its artifact**: a purl such as `pkg:oci/receipts@sha256:…?repository_url=ghcr.io/acme/receipts`, or `pkg:docker/acme/receipts@1.2`.
4. **A rule** in the configuration, for tools that can't name the entity:

   ```yaml
   rules:
     - when: "type == 'cdevents.pipelinerun.finished.v1'"
       entity: "'component:default/' + event.subject.content.pipelineName"
   ```

An event that matches nothing is `unmatched`, and a URL two Repositories share is too: name the entity then.

## Answers

| Status | Means | The tool |
|---|---|---|
| `202` `accepted` | Taken, and published | Is done |
| `200` `duplicate` | One with its `source` and `id` came in the last day | Is done |
| `400` `invalid` / `too_old` | Not a CDEvent, or its timestamp is more than a day ago or 5 minutes ahead | Fixes the event |
| `403` `forbidden` | The sender lacks `cdevents.event.create` on the entity | Asks for the grant |
| `422` `unmatched` / `unsupported_type` | About no entity the sender can read, or of a type not taken | Names the entity, or sends another type |
| `413` | Over `maxBodyBytes`, or over 100 events | Sends fewer |
| `429` | Over `rateLimit.eventsPerMinute` for the sender | Tries again after `Retry-After` |
| `503` | The catalog or permissions can't be read, or events can't be kept | Tries again after `Retry-After` |

A batch is always `200`, with each event's status in `results`, in order. The answer is given after the event is on disk.

## Permissions

| Permission, on the entity | Who holds it |
|---|---|
| `cdevents.event.create` | The service accounts tools send with, on their team's entities |
| `cdevents.event.read` | Whoever reads the events: the workflows plugin, and accounts of event subscriptions |

Each call is audited as `cdevents.event.create`: the events taken, and how many were refused and why.

## Configuration

| Option | Default | What it does |
|---|---|---|
| `maxBodyBytes` | `1048576` | The largest request taken, in bytes, from 64 KiB to 10 MiB. A larger one is answered `413`. |
| `rateLimit` | | How many events each sender can send. |
| `rateLimit.eventsPerMinute` | `600` | Events a minute for each sender, a service account or plugin, from 1 to 100000. Past it, `429` with `Retry-After`. |
| `rules` | none | How events that name no entity, Repository URL or image are tied to one, up to 50. The first rule whose `when` is true and whose `entity` gives a ref wins. |
| `rules[].when` | always | A CEL expression of `event` (the CDEvent as sent) and `type` (its `cdevents.v1` type), giving a bool. |
| `rules[].entity` | | A CEL expression giving the entity's ref, such as `'component:default/' + event.subject.content.pipelineName`. |

## Data

The plugin keeps, in its data directory:

- `events.jsonl`: the events of the last day, for `listEvents`, written before a tool is answered. `events.jsonl.published` says how far core has them: events after it are published when the plugin starts.
- `seen.json`: the events' sources and ids of the last day, to tell one sent again.

See [the backup guide](../guides/backup.md).

## More than one replica

The day of events and the ids seen are files of one replica. With more than one, they move to the shared store kigumi's multi-instance work puts in core; until then, run one replica.

## Metrics

| Metric | Type | Labels | What it counts |
|---|---|---|---|
| `event_intake_events_received_total` | counter | `status` | Events sent to the plugin, by status: `accepted`, `duplicate`, `unmatched`, `forbidden`, `invalid`, `unsupported_type` or `too_old`. |
| `event_intake_events_published_total` | counter | `type` | Events core took from the plugin, by type. |
| `event_intake_publish_backlog` | gauge | | Events taken and not yet published to core. A backlog that grows means core can't take them. |

## Development

```sh
make build   # bin/event-intake and bin/plugin.yml
make test
```
