# Incoming webhooks

Some tools can only send their own webhooks, such as GitHub or a monitoring tool. Your team gives such a tool an address in kigumi with an `IncomingWebhook` in the catalog. [event-intake](../README.md) checks that each request is from the tool, and makes an event of it.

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

The tool then posts to `https://kigumi.example.com/api/_cap/cdevents.v1/hooks/default/github`.

## Set it up

1. **The platform team** sets this once in `kigumi.yml`:
   - `assumeServiceAccounts: true` on the event-intake plugin.
   - `secretsDir` in its `config`.
   - `event-intake/schemas` in the catalog's `extraKindSchemas`.
2. **Your team** makes a service account with `event-intake` in `spec.assumableBy`. Grant it `cdevents.event.create` and `catalog.entity.read` on the entities the events are about.
3. **Put the tool's secret** in [`secretsDir`](#secrets).
4. **Add the IncomingWebhook** to the catalog, and its address to the tool.
5. **Send a test** from the tool, and look at the [Received tab](#see-what-came).

`kigumi catalog validate --server` finds a missing secret. It also finds an account that isn't the owner's, or that doesn't name event-intake.

## How it connects

An arrow goes from the entity that has the field to the one it names. In the catalog, both entities show it as a relation.

<!-- kinds: Made from the schemas by `go test -run TestPluginDocs -update` in sdk/go/. Edit those, not this part. -->

```mermaid
flowchart TB
    incomingwebhook_events_kigumi("<b>IncomingWebhook</b>"):::plugin
    group("<b>Group</b>"):::core
    serviceaccount("<b>ServiceAccount</b>"):::signin

    incomingwebhook_events_kigumi -- "ownedBy" --> group
    incomingwebhook_events_kigumi -- "sendsAs" --> serviceaccount

    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

<!-- /kinds -->

## Check that a request is from the tool

Pick one `verify.type`, and add a block with the same name:

| Type | The tool sends |
|---|---|
| `standardWebhooks` | `webhook-id`, `webhook-timestamp` and `webhook-signature`. One signed more than 5 minutes ago is refused. |
| `hmac` | A signature of the body in a header. |
| `token` | A token in a header. |
| `basic` | HTTP Basic. The secret is `user:password`. |

The defaults of `hmac` fit GitHub, and those of `token` a Bearer token:

| Option | Default | Description |
|---|---|---|
| `hmac.header` | `X-Hub-Signature-256` | The header with the signature. |
| `hmac.algorithm` | `sha256` | `sha256`, `sha1` or `sha512`. |
| `hmac.prefix` | `<algorithm>=` | What comes before the signature. |
| `hmac.encoding` | `hex` | `hex` or `base64`. |
| `token.header` | `Authorization` | The header with the token, such as `X-Gitlab-Token`. |
| `token.scheme` | `Bearer` in `Authorization`, else none | The word before the token. |

**`allowedSources`** also limits requests to the addresses and CIDR ranges you list.

### Secrets

An IncomingWebhook names its secret. The secret itself is a file in the owner's folder: `<secretsDir>/<namespace>/<group>/<name>`. A team can only name secrets in its own folder.

To change one, add the new secret on a line of its own, and give it to the tool. Then remove the old line. Both work in between.

## Make an event of a request

`mappings` are tried in order. The first whose `when` is true makes the event.

| Field | Description |
|---|---|
| `when` | The condition. Without it, the mapping takes every request. |
| `type` | Required. The CDEvent to make, such as `pipelinerun.finished`: one of [these](../README.md#events), without `dev.cdevents.` and the version. |
| `id` | Required. The event's id. A request sent again with the same id is one event. |
| `entity` | What it is about. Without it, `fields.repository` or `fields.artifactId` [decides](../README.md#which-entity-an-event-is-about). |
| `subject` | The id of the run, change or incident. The default is `id`. |
| `timestamp` | When it happened, in RFC 3339. The default is now. |
| `fields` | `outcome`, `name`, `url`, `repository`, `artifactId`, `environment` and `description`. |

All but `type` are [CEL expressions](../../guides/expressions.md) that can use:

- `body`: the request's JSON. For a form, it is the JSON in its `payload` field.
- `headers`: the headers, with lowercase names.

**Each must give a string,** except `when`. Wrap a number: `string(body.workflow_run.id)`.

**If the request doesn't have what an expression names,** `subject`, `timestamp` and `fields` are left out. An `id` or `entity` fails the request with `422 map_failed`, and a `when` doesn't match.

## What the tool gets as an answer

| Answer | Means |
|---|---|
| `204` | No mapping takes this request. |
| `401` | The check failed, the secret can't be used, or there is no such IncomingWebhook. |
| `403` | The account isn't the owner's, doesn't name event-intake, or has no `cdevents.event.create`. |
| `422`, `map_failed` | A mapping couldn't make an event. |
| `503` | The plugin is still starting. The tool should try again. |
| Others | As for [any event](../README.md#answers). |

The `401` is always the same, so a stranger can't find out which webhooks exist. The Received tab and the `Ready` condition show the real reason.

## See what came

An IncomingWebhook's page has a **Received** tab with the latest 200 requests from the tool. It also has the latest 20 that were refused, kept apart so that a stranger's requests can't push out the tool's. Each shows the event it made, or why it made none.

**Details** has the headers, the body and the event, for the latest 50. Credentials and signatures show as `…`, and bodies are cut at 16 KiB. A refused request shows no body.

| Permission, on the IncomingWebhook | Lets you |
|---|---|
| `event-intake.delivery.read` | See the tab. |
| `event-intake.payload.read` | Also open **Details**. |

Each look at **Details**, and each refused request, is [in the audit trail](../README.md#in-the-audit-trail). If the IncomingWebhook gets another owner, the tab starts empty.

The page also shows two conditions:

- **`Ready`:** can it take requests, and if not, why. For example, there is no secret, or the account isn't the owner's.
- **`Receiving`:** how the last request from the tool went. Refused requests don't change it.
