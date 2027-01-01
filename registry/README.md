# registry

Connects kigumi to your artifact registries. When an image is pushed, it can start a Workflow. An image's page in the catalog shows its tags. Other plugins learn what software the image contains.

It works with Harbor, GitHub's container registry, Docker Hub, Quay, Azure Container Registry, Amazon ECR and Artifactory. It also works with any registry that sends the distribution spec's notifications.

| You want to | Read |
|---|---|
| Start a run when an image is pushed | [Quick start](#quick-start) |
| Set up the webhook in your registry | [Registries](#registries) |
| Show tags in the catalog | [Tags](docs/tags.md) |
| Tell which software images contain | [Software in images](docs/software.md) |
| Pass events on from Argo Events | [Forwarders](#forwarders) |
| Find out why a push did nothing | [If a push starts nothing](#if-a-push-starts-nothing) |

## Quick start

1. Make a secret for the registry's webhooks, and save it in a file in `secretsDir`:

   ```sh
   openssl rand -hex 32 > /etc/kigumi/registry/harbor-webhook
   ```

2. Configure the registry in `kigumi.yml`:

   ```yaml
   plugins:
     - name: registry
       config:
         secretsDir: /etc/kigumi/registry
         registries:
           - id: harbor
             type: harbor
             host: harbor.example.com
             webhookSecret: harbor-webhook
   ```

3. In Harbor, add a webhook to the project:

   | Setting | Value |
   |---|---|
   | Endpoint URL | `https://kigumi.example.com/api/_cap/registry.v1/registries/harbor/hooks` |
   | Auth Header | The secret from step 1 |
   | Event type | Artifact pushed |
   | Payload format | Default |

4. Add a `Repository` entity of `type: oci` for the image, with `oci://harbor.example.com/<project>/<name>` as its `spec.url`. Pushes to it now publish events.

5. Start runs from them with a [Workflow trigger](../workflows/docs/triggers.md#image-triggers):

   ```yaml
   triggers:
     - name: deploy-on-release
       serviceAccount: ci-deployer
       repository:
         ref: payments-api-image
         image:
           tags: {include: ["v*"]}
       with:
         IMAGE: "{trigger.image}@{trigger.digest}"
   ```

The plugin never creates webhooks in a registry. You or whoever runs the registry does that.

## What makes an event

Each tag pushed makes one `registry.push.v1` event, with its digest if the registry sends one.

These make none:

- An image that no `Repository` in the catalog names, or only archived ones.
- A push by digest alone, such as each platform of a multi-platform image.
- Deletes, scans and everything else.

**Docker Hub and Quay send no digest.** Have the run look up the tag's digest first, and deploy by that.

## Registries

Each registry sends the secret its own way. The plugin checks it before it reads the body.

| Type | `host` | Set up the webhook with |
|---|---|---|
| `harbor` | Required | The secret as the webhook's **Auth Header**. |
| `distribution` | Required | The secret as an `Authorization` header, in the registry's `notifications.endpoints[].headers`. |
| `ghcr` | `ghcr.io` | A GitHub webhook for `package` events, on the organisation or repository, with the secret as its secret. GitHub signs with it. |
| `acr` | Required | A custom header `X-Registry-Token: <the secret>`. |
| `ecr` | `<account>.dkr.ecr.<region>.amazonaws.com` | An EventBridge rule for `ECR Image Action`. It sends to an API destination, whose connection has the API key header `X-Registry-Token`. |
| `artifactory` | Required | A Docker `pushed` webhook, with a custom header `X-Registry-Token`. |
| `dockerhub` | `docker.io` | `?token=<the secret>` at the end of the URL. |
| `quay` | `quay.io` | `?token=<the secret>` at the end of the URL. |

- **Docker Hub and Quay** can't send headers, so they store the URL with the secret in it. Set `allowedAddresses` to the addresses they publish, and change the secret now and then. kigumi never logs the URL's query.
- **ECR** events from another account or region are ignored.
- **Artifactory** images are `<host>/<repo key>/<image>`.
- **The host always comes from your configuration,** never from what the webhook claims.

### Change a secret

1. Put the new secret on the first line of its file, and the old one on the second. Both now work, without a restart.
2. Change the secret in the registry.
3. Remove the old line.

## Forwarders

If a tool such as Argo Events already gets the registry's events, it can pass them on. It posts the body exactly as the registry sent it:

```
POST https://kigumi.example.com/api/_cap/registry.v1/registries/<id>/events
Authorization: Bearer <a token of the forwarder's service account>
```

For `ghcr`, it also sends GitHub's `X-GitHub-Event` and `X-GitHub-Delivery` headers.

> [!WARNING]
> The service account needs `registry.event.create`. Whoever has it can start the runs of every image trigger, so grant it only to the forwarder. The plugin doesn't check the registry's secret here: the forwarder must.

You can use a webhook and a forwarder at once. The same push is one event.

## If a push starts nothing

Look at what the registry got as an answer:

| Answer | Means | Do this |
|---|---|---|
| `202`, `received` | Taken. | See below. |
| `202`, `duplicate` | It came before. | Nothing. |
| `202`, `ignored` | No tagged image was pushed. | Nothing, if it was a ping, a delete or a scan. |
| `400` | Not this registry's kind of webhook. | Check the payload format and `type`. |
| `401` | The secret is wrong, or its file can't be read. | Check both. For a forwarder: its token. |
| `403` | The address isn't in `allowedAddresses`. For a forwarder: no `registry.event.create`. | Add it. |
| `413` | Larger than `maxBodyBytes`. | Raise it. |
| `503` | Too many webhooks wait, or permissions can't be checked. | The registry should try again. |

If it was taken, look at `registry_pushes_dropped_total`. `no_repository` means that no `Repository` has this URL, or that the plugin can't read it ([Permissions](#permissions)).

**Refused webhooks** are in the audit trail as `registry.webhook.refuse`, at most one a minute for each address and reason. Forwarded events are there as `registry.event.create`.

## Permissions

| Permission | Who needs it |
|---|---|
| `registry.event.create` | A forwarder's service account, and nobody else. |
| `registry.event.read` | Whoever reads the event log, such as the workflows plugin. |
| `registry.tag.read` | People who look at tags, on the Repository. Without it, they don't see the tabs. |
| `registry.image.read` | Plugins that look up the digest of any image's tag. Not for people. |
| `software-source.image.read` | Plugins that ask what [software](docs/software.md) any image contains. Not for people. |

**The plugin itself** must be able to read Repositories. If your catalog is closed, grant it `catalog.entity.read` with [permission-rbac](../permission-rbac/README.md). Without this, every push is dropped as `no_repository`:

```yaml
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: registry-reads-repositories}
spec:
  role: plugin-reader          # a Role with catalog.entity.read
  plugins: [registry]
  resources: {types: [catalog-entity], kinds: [repository]}
```

## Configuration

| Key | Default | Description |
|---|---|---|
| `repositoryTabs` | | The [Tags tab](docs/tags.md) on a Repository's page. |
| `repositoryTabs.match` | oci Repositories | The entities that get it: an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors). |
| `entityTab` | | The [Images tab](docs/tags.md) on the pages of entities with oci Repositories in `spec.repositories`. |
| `entityTab.match` | components, APIs, resources and systems | The entities that get it. |
| `secretsDir` | none | The directory with the registries' secrets, one file each, such as a mounted Kubernetes Secret. Required when a registry names a secret. Files are read on every use. |
| `maxBodyBytes` | `1048576` | The largest webhook taken, 64 KiB to 10 MiB. |
| `maxKeptBytes` | `268435456` | About how much memory the last day's events can take, 16 MiB to 16 GiB, and up to twice that on disk. Past it, the oldest published events are dropped early. |
| `spool` | | Webhooks waiting to become events, on disk. |
| `spool.maxItems` | `10000` | How many can wait, 100 to 1000000. Past it, the answer is `503`. |
| `registries` | none | The registries, up to 50. |
| `registries[].id` | | Its id, in its webhook URL: `/api/_cap/registry.v1/registries/<id>/hooks`. Lowercase letters, digits and `-`. |
| `registries[].type` | | `harbor`, `ghcr`, `dockerhub`, `quay`, `acr`, `ecr`, `artifactory` or `distribution`. |
| `registries[].host` | the hosted registry | Its host as image names have it, such as `harbor.example.com`. Required, except for `ghcr`, `dockerhub` and `quay`. |
| `registries[].webhookSecret` | none | The file in `secretsDir` with the [webhook secret](#change-a-secret). Without it, pushes are taken only from a [forwarder](#forwarders). |
| `registries[].title` | its type's name | The name people see, up to 100 characters. |
| `registries[].read` | anonymous | The [credential to read tags and SBOMs](docs/tags.md#give-the-plugin-read-access). |
| `registries[].read.source` | `none` | `none`, `token` (not for `ecr`) or `aws` (only for `ecr`). |
| `registries[].read.token` | | Source `token`: a read-only token or password. |
| `registries[].read.token.file` | | The file in `secretsDir` that has it. |
| `registries[].read.token.username` | `token` | The user it belongs to, for a registry that wants one. |
| `registries[].read.aws` | | Source `aws`: AWS credentials from the default chain. |
| `registries[].read.aws.roleArn` | none | A role to assume first. |
| `registries[].read.aws.externalId` | none | The external ID the role's trust policy asks for. |
| `registries[].caFile` | the system's | A PEM file with your private CA, trusted besides the system's. A path, not a file in `secretsDir`. |
| `registries[].allowedAddresses` | any | The addresses or CIDR ranges its webhooks can come from. Set it for Docker Hub and Quay. |

## Data

In its [database](../../kigumi/docs/configuration/database.md), the plugin keeps:

- **Webhooks waiting to become events.** Each is kept before the registry gets its answer, so a restart loses none. A slow registry doesn't hold up the others, and each repository's pushes stay in order.
- **The last day's events,** and which of them kigumi has. The rest are published when the plugin starts.
- **[The software in images](docs/software.md)** that someone asked about in the last 90 days.

While the database is down, a registry gets `503` for its webhooks. Not every registry sends them again by itself.

See [Backing up the plugins](../guides/backup.md).

## Metrics

kigumi adds these to `/_kigumi/metrics` with `plugin="registry"`, together with [the SDK's metrics](../sdk/README.md#the-sdks-metrics).

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `registry_webhooks_total` | counter | `registry`, `source` (`direct`, `forwarded`), `result` | Webhooks taken or refused: `accepted`, `duplicate`, `ignored`, `bad_request`, `unavailable`, or why one was refused: `bad_secret`, `bad_address` or `no_secret` |
| `registry_events_total` | counter | `registry` | Push events core took |
| `registry_events_skipped_total` | counter | `type` | Events core refused, by type. They are kept for `listEvents` but not published; the log has why |
| `registry_pushes_dropped_total` | counter | `registry`, `reason` | Pushes that made no event: `no_repository`, `archived`, `duplicate`, `unreadable` or `too_old` |
| `registry_tag_reads_total` | counter | `registry`, `result` | Reads of a repository's tags: `ok`, `cached`, `not_found`, `refused` (check `read`), `failed` or `unreachable` |
| `registry_software_reads_total` | counter | `registry`, `result` | Reads of an image's [software](docs/software.md): `ok`, or [why not](docs/software.md#why-software-is-missing) |
| `registry_image_resolves_total` | counter | `registry`, `result` | Tags whose digest was looked up: `ok`, `not_found`, `refused` or `unavailable` |
| `registry_image_relates_total` | counter | `registry`, `result` | Images whose platforms were looked up: `ok`, `not_found`, `refused` or `unavailable` |
| `registry_spool_depth` | gauge | | Webhooks taken and not yet made into events: a plugin that falls behind shows here first |
| `registry_publish_backlog` | gauge | | Events made and not yet published to core. A backlog that grows means core can't take them |
| `registry_kept_bytes` | gauge | | About how many bytes the events kept take, of `maxKeptBytes` |

## Development

```sh
make build
make test
```

The plugin provides `registry.v1` and `software-source.v1`. The sample webhooks in `testdata` follow each registry's documented payload, with made-up names and digests.
