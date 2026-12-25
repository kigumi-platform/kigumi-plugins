# event-intake

Takes delivery events into kigumi from the tools around it: CI, deploy tools, test runners and incident tools. It provides [`cdevents.v1`](../../kigumi/spec/capabilities/cdevents.v1/openapi.yml): events come in as [CDEvents](https://cdevents.dev), each is tied to the catalog entity it is about, and published as one of eight `cdevents.*` types. [Workflows' triggers](../workflows/README.md#event-triggers) and teams' [event subscriptions](../notify-webhook/README.md#event-subscriptions) react to them, from any tool alike.

## What it does and does not do

- **Takes CDEvents** at `/api/_cap/cdevents.v1/events`, in every CloudEvents mode (binary, structured, batch), or as plain JSON.
- **Ties each event to an entity, as the sender.** The sender reads the entity itself, so a tool never learns of an entity its account can't see.
- **Checks who may send.** The sender needs `cdevents.event.create` on the entity: a team's CI speaks only for the team's entities.
- **Drops duplicates** by the event's `source`, `id` and type, from the same sender about the same entity, for a day.
- **Never loses an accepted event.** It is on disk before the answer, and published to core in order once core is back. A write cut short by a crash or a full disk costs no other event.
- **Keeps a day of events** for subscribers that missed some (`listEvents`).
- **Takes tools' own webhooks** through a team's IncomingWebhook, for tools that can't send CDEvents, such as GitHub or a monitoring tool.
- **Does not** keep a history of events beyond a day, or show them on a page. It doesn't take other CDEvents types, or custom ones (`dev.cdeventsx.*`).

## Quick start

1. Add the plugin to `kigumi.yml`:

   ```yaml
   plugins:
     - name: event-intake
       run: /usr/local/bin/event-intake
   ```

2. If the catalog is closed (the default), let the plugin read IncomingWebhooks, service accounts and groups (an owner it can't read is left out of what it reads):

   ```yaml
   apiVersion: rbac.kigumi/v1
   kind: RoleBinding
   metadata: { name: event-intake-reads-hooks }
   spec:
     role: plugin-reader          # catalog.entity.read
     plugins: [event-intake]
     resources: { types: [catalog-entity], kinds: [incomingwebhook.events.kigumi, serviceaccount, group] }
   ```

   For IncomingWebhooks, also set `assumeServiceAccounts: true` on the plugin and `config.secretsDir`.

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

4. Send an event from the CI job, with the account's token (an API token, or a CI job's token exchanged for one):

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

   Ready-made requests for GitHub Actions, GitHub webhooks and Argo Events are in [Events](../guides/events.md).

## Incoming webhooks

A tool that can't send CDEvents posts its own webhook to an IncomingWebhook the team declares in the catalog. event-intake checks the request is the tool's, makes a CDEvent of it, and takes it as the team's service account.

```yaml
apiVersion: events.kigumi/v1
kind: IncomingWebhook
metadata: { name: github, namespace: default }
spec:
  owner: dev
  serviceAccount: dev-ci            # dev's, with event-intake in spec.assumableBy
  verify:
    type: hmac                      # X-Hub-Signature-256: sha256=<hex>, GitHub's
    hmac: { secret: github-hook }   # <secretsDir>/default/dev/github-hook
  allowedSources: [192.30.252.0/22] # optional
  mappings:
    - when: "headers['x-github-event'] == 'workflow_run' && body.action == 'completed'"
      type: pipelinerun.finished
      id: "headers['x-github-delivery']"
      entity: "'component:default/' + body.repository.name"
      fields:
        outcome: "body.workflow_run.conclusion == 'success' ? 'success' : 'failure'"
        url: body.workflow_run.html_url
```

The tool posts to `https://kigumi.example.com/api/_cap/cdevents.v1/hooks/default/github`. Load the kind with the catalog's `extraKindSchemas` (`event-intake/schemas`); `kigumi catalog validate` reports a missing secret, or an account that isn't the owner's or doesn't name event-intake.

**Checking the request.** `verify.type` picks one:

| Type | The tool sends |
|---|---|
| `standardWebhooks` | `webhook-id`, `webhook-timestamp` and `webhook-signature`; one signed more than 5 minutes ago is refused |
| `hmac` | An HMAC of the body in a header: `header` (`X-Hub-Signature-256`), `algorithm` (`sha256`, `sha1` or `sha512`), `prefix` (`<algorithm>=`), `encoding` (`hex` or `base64`) |
| `token` | A token in `header`: `Authorization` with `scheme` `Bearer` by default, or one of the tool's, such as `X-Gitlab-Token` |
| `basic` | HTTP Basic; the secret is `user:password` |

Secrets are named, never written in the catalog. Each is a file in the owner's folder, `<secretsDir>/<namespace>/<group>/<name>`, so a team can only name its own. A file holds one value a line: add the new one, move the tool to it, then drop the old.

**Mapping.** The first mapping whose `when` is true makes the event. Each field is a CEL expression of `body` (the JSON, or a form's `payload` field) and `headers` (lowercase names). Each gives a string: wrap a number in `string()`, as `string(body.workflow_run.id)`. A field, `subject` or `timestamp` naming what the request hasn't is left out; an `id` or `entity` that can't be worked out fails the request (`422 map_failed`). `id` is required: a redelivery with the same id is one event. `entity` is optional; without it, the event is matched by `fields.repository` or `fields.artifactId`, as any CDEvent. A request no mapping takes is answered `204`.

**Answers.** A path that names no IncomingWebhook and a request that fails its check are both `401`, so the answer doesn't tell which exist. A secret that is missing or can't be used is `401` too: the Received tab and the `Ready` condition show it. Refusals are audited as `cdevents.webhook.refuse`, one event per IncomingWebhook and address each minute. Otherwise the answer is as for one event below; `403` also when the account isn't the owner's or doesn't name event-intake.

### The Received tab

An IncomingWebhook's page has a Received tab: its latest 200 requests checked as the tool's, and apart from them its latest 20 refused, so strangers' requests can't push the tool's out. Each shows what it came to: an event made, sent before, filtered out, refused and why, or why no event was made. When an IncomingWebhook gets another owner, the tab starts empty. Details shows a request's headers, credentials and signatures as `…`, its body (not for a refused one) and the event made of it.

| Permission, on the IncomingWebhook | Lets one |
|---|---|
| `event-intake.delivery.read` | See the tab |
| `event-intake.payload.read` | See Details. Each look is audited as `event-intake.payload.read` |

Its page also shows two conditions: `Ready`, False with why when it can't take requests (no secret, an account that isn't the owner's), and `Receiving`, how its last request checked as the tool's went. Refused requests don't change it, so strangers can't make a webhook look broken.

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
| `200` `duplicate` | The sender sent one with its `source`, `id` and type about the entity in the last day | Is done |
| `400` `invalid` / `too_old` | Not a CDEvent, over 16 KiB with what kigumi adds, or its timestamp is more than a day ago or 5 minutes ahead | Fixes the event |
| `403` `forbidden` | The sender lacks `cdevents.event.create` on the entity | Asks for the grant |
| `422` `unmatched` / `unsupported_type` | About no entity the sender can read, or of a type not taken | Names the entity, or sends another type |
| `413` | Over `maxBodyBytes`, or over 100 events | Sends fewer |
| `429` | Over `rateLimit.eventsPerMinute` for the sender, or its events kept take a quarter of `maxKeptBytes` | Tries again after `Retry-After` |
| `503` | The catalog or permissions can't be read, or events can't be kept, such as when they take all of `maxKeptBytes` | Tries again after `Retry-After` |

A batch is always `200`, with each event's status in `results`, in order. The answer is given after the event is on disk.

## Permissions

| Permission, on the entity | Who holds it |
|---|---|
| `cdevents.event.create` | The service accounts tools send with, on their team's entities |
| `cdevents.event.read` | Whoever reads the events: the workflows plugin, and accounts of event subscriptions |

Each call is audited as `cdevents.event.create`: the events taken, and how many were refused and why. Events from an incoming webhook are audited as its service account, and name the IncomingWebhook in `data.via`.

## Configuration

| Option | Default | What it does |
|---|---|---|
| `maxBodyBytes` | `1048576` | The largest request taken, in bytes, from 64 KiB to 10 MiB. A larger one is answered `413`. |
| `maxKeptBytes` | `268435456` | About how many bytes the last day's events may take, from 16 MiB to 16 GiB. They are kept in memory, and take up to about twice that on disk. Each sender's may take a quarter, so one can't fill it for all. |
| `rateLimit` | | How many events each sender can send. |
| `rateLimit.eventsPerMinute` | `600` | Events a minute for each sender, a service account or plugin, from 1 to 100000. Past it, `429` with `Retry-After`. A larger batch goes when the sender sent nothing for a minute, and counts against the next ones. |
| `secretsDir` | none | Where incoming webhooks' secrets are: `<secretsDir>/<namespace>/<group>/<name>`. Without it, no incoming webhook takes requests. |
| `rules` | none | How events that name no entity, Repository URL or image are tied to one, up to 50. The first rule whose `when` is true and whose `entity` gives a ref wins. |
| `rules[].when` | always | A CEL expression of `event` (the CDEvent as sent) and `type` (its `cdevents.v1` type), giving a bool. |
| `rules[].entity` | | A CEL expression giving the entity's ref, such as `'component:default/' + event.subject.content.pipelineName`. |

## Data

The plugin keeps, in its data directory:

- `events.jsonl`: the events of the last day, for `listEvents` and to tell one sent again, and older ones core has yet to take, written before a tool is answered. `events.jsonl.published` says how far core has them: events after it are published when the plugin starts.
- `received/`: each incoming webhook's latest requests, for its Received tab.

See [the backup guide](../guides/backup.md).

## More than one replica

The day of events is a file of one replica. With more than one, it moves to the shared store kigumi's multi-instance work puts in core; until then, run one replica.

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
