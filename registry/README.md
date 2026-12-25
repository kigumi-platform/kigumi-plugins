# registry

Connects kigumi to artifact registries: Harbor, GitHub's container registry, Docker Hub, Quay, Azure Container Registry, Amazon ECR, Artifactory and any registry that sends the distribution spec's notifications. It provides registry.v1.

## What it does and does not do

- Takes each registry's webhooks, from the registry itself or from a tool that already takes them, such as Argo Events.
- Matches each image pushed to the catalog's Repositories of type `oci` by URL, such as `oci://harbor.example.com/payments/api`. A push to an image no Repository names, or only archived ones, is dropped.
- Publishes one `registry.push.v1` event for each tag pushed, with its digest where the registry sends one. Workflows' image triggers start runs from them.

- Shows each oci Repository's tags on its page (the Tags tab), and the tags of an entity's images on its page (the Images tab), read from the registry when someone looks.

It never creates webhooks on a registry. Whoever administers the registry, or the forwarding tool, does that.

Tags and digests are events, not entities. A push by digest alone, such as each platform's manifest of a multi-platform image, makes no event. Deletes, scans and other events are taken and ignored.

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

4. Name the image in a `Repository` entity of `type: oci` whose `spec.url` is `oci://harbor.example.com/<project>/<name>`. Pushes to it now publish events.

5. Start runs from them with a Workflow trigger:

   ```yaml
   triggers:
     - name: deploy-on-release
       serviceAccount: ci-deployer
       repository:
         ref: payments-api-image
         image:
           tags: {include: ["v*"]}
       with:
         IMAGE: "{trigger.digest}"
   ```

## Registries

Each registry sends its secret its own way. The plugin checks it before it reads the body.

| Type | Host | How its webhooks carry the secret |
|---|---|---|
| `harbor` | Required | The webhook's Auth Header. Core passes it on as `X-Kigumi-Webhook-Authorization`. |
| `distribution` | Required | An `Authorization` header in the registry's `notifications.endpoints[].headers`. |
| `ghcr` | `ghcr.io` | HMAC-SHA256 of the body, `X-Hub-Signature-256`: a GitHub webhook of `package` events, on the organisation or repository. |
| `acr` | Required | A custom header `X-Registry-Token: <the secret>` on the ACR webhook. |
| `ecr` | Required, `<account>.dkr.ecr.<region>.amazonaws.com` | An EventBridge rule for `ECR Image Action` to an API destination, whose connection sends the API key header `X-Registry-Token`. Events of another account or region are ignored. |
| `artifactory` | Required | A custom header `X-Registry-Token` on a Docker `pushed` webhook. The image is `<host>/<repo key>/<image>`. |
| `dockerhub` | `docker.io` | The query parameter `?token=<the secret>` in the webhook URL. Docker Hub can't send headers. |
| `quay` | `quay.io` | The query parameter `?token=<the secret>` in the notification's URL. |

Core and the plugin never log a query string. Docker Hub and Quay still keep the URL with the secret, so set `allowedAddresses` where they publish theirs, and rotate the secret like any other.

Docker Hub and Quay send no digest. A run that deploys should resolve the tag to a digest first, and then deploy by the digest.

The plugin matches pushes on the configured `host`, never on a host the payload names.

### Rotating a secret

Put the new secret on the first line of its file and the old one on the second. The plugin reads the file on every webhook, so both work at once. Change the secret on the registry, then remove the old line.

## Forwarders

A tool that already takes the registry's events, such as Argo Events, can pass them on instead. It posts the body as the registry sent it to:

```
POST https://kigumi.example.com/api/_cap/registry.v1/registries/<id>/events
Authorization: Bearer <a token of the forwarder's service account>
```

For `ghcr`, it also sends GitHub's `X-GitHub-Event` and `X-GitHub-Delivery` headers.

The service account needs `registry.event.create`. Holding it starts every image trigger's runs, so grant it to the forwarder alone. The forwarder checks the registry's secret itself.

The same push heard both ways, straight and forwarded, is one push.

## Answers

| The plugin answers | When | The registry or forwarder |
|---|---|---|
| `202`, `received` | It kept the webhook | Is done |
| `202`, `duplicate` | It took this delivery already | Is done |
| `202`, `ignored` | No tagged image was pushed, such as a delete, a scan or a ping | Is done |
| `400` | The body isn't the registry's webhook | Fix the registry's payload format |
| `401` / `403` | The secret or address is wrong | Fix the secret |
| `413` | The body is over `maxBodyBytes` | Raise it |
| `503`, `Retry-After` | The spool is full | Tries again |

Refused webhooks are recorded in the audit log as `registry.webhook.refuse`, one event a minute for each address and reason.

## Tags

The Tags tab lists an oci Repository's tags, read from its registry through the OCI Distribution API. An entity that names oci Repositories in `spec.repositories`, such as a component with its image and its Helm chart, gets an Images tab with each one's tags.

Each tag shows what it is, from its manifest:

| Kind | What it is | Also shown |
|---|---|---|
| Image | One platform's image | Its platform, size and when it was built |
| Multi-platform | An index of images | Its platforms; size and time of one of them |
| Helm chart | A chart pushed with `helm push` | Its name, version and app version |
| Artifact | Anything else, such as a WebAssembly module or a policy bundle | Its artifact type |

Signatures, attestations and SBOMs that cosign tags beside an image (`sha256-<hex>.sig`, `.att`, `.sbom`) aren't listed on their own. The tag they're for is marked signed, attested or SBOM.

Tags are sorted versions first, newest first, then the rest by name. The plugin reads up to 1000 tags of a repository. Each tag's manifest is read for the page shown only. What it read is kept for a minute, or until a push to the repository is heard.

Copy buttons give the pull reference, `host/path:tag` or `host/path@sha256:...`.

Reads use the registry's `read` credential: a `source`, and that source's block. A source added later gets a block of its own, so config keeps working:

```yaml
registries:
  - id: harbor
    type: harbor
    host: harbor.example.com
    read:
      source: token            # none (the default), token or aws
      token:
        file: harbor-read      # in secretsDir
        username: robot$kigumi
  - id: prod
    type: ecr
    host: 123456789012.dkr.ecr.eu-west-1.amazonaws.com
    read:
      source: aws
      aws:
        roleArn: arn:aws:iam::123456789012:role/kigumi-registry-read   # optional
```

With source `token`:

| Type | token.file | token.username |
|---|---|---|
| `harbor` | A robot account's secret, with pull on the projects | The robot account, `robot$name` |
| `ghcr` | A personal access token or app token with `read:packages` | The token's user |
| `dockerhub` | A personal access token, read-only | The Docker Hub user |
| `quay` | A robot account's token | The robot account, `org+name` |
| `acr` | A token or service principal password with pull | Its name |
| `artifactory` | An access token or identity token | The user |
| `distribution` | The password its token service takes | The user |

The plugin asks the registry's token service for a pull token for each repository, as `docker pull` does, and keeps it until it expires.

The read credential is the plugin's own, shared by everyone who opens the tabs. Give it read access only. Who sees what is kigumi's call: a person sees a Repository's tags with `registry.tag.read` on a Repository they can read.

ECR takes source `aws`. The plugin asks ECR for an authorization token with AWS credentials from the SDK's default chain: IRSA or EKS Pod Identity on Kubernetes, an ECS task role, an instance profile, or the environment. It keeps the token until shortly before it expires (12 hours). With `aws.roleArn`, it assumes that role first, with `aws.externalId` if set, such as for a registry in another account. CloudTrail shows the session as `kigumi-registry-<id>`. FIPS endpoints and proxies come from the AWS environment, such as `AWS_USE_FIPS_ENDPOINT` and `HTTPS_PROXY`. Without source `aws`, an ECR registry's tabs are hidden. The identity needs this policy, or the managed `AmazonEC2ContainerRegistryReadOnly`:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    { "Effect": "Allow", "Action": "ecr:GetAuthorizationToken", "Resource": "*" },
    { "Effect": "Allow",
      "Action": ["ecr:ListImages", "ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer"],
      "Resource": "arn:aws:ecr:eu-west-1:123456789012:repository/*" }
  ]
}
```

## Permissions

| Permission | Who needs it |
|---|---|
| `registry.event.create` | A forwarder's service account, to pass a registry's events on |
| `registry.event.read` | Whoever reads the event log, such as the workflows plugin |
| `registry.tag.read` | People who see an oci Repository's tags, on that Repository. Without it, the Tags and Images tabs are hidden |

The plugin reads the Repository an image push names from the catalog as itself. On a closed catalog, grant it `catalog.entity.read` on Repositories; with [permission-rbac](../permission-rbac/README.md):

```yaml
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: registry-reads-repositories}
spec:
  role: plugin-reader          # a Role with catalog.entity.read
  plugins: [registry]
  resources: {types: [catalog-entity], kinds: [repository]}
```

Without it, every push is dropped as `no_repository`.

## Configuration

| Key | Default | Description |
|---|---|---|
| `repositoryTabs` | oci Repositories | The Tags tab on a Repository's page. |
| `repositoryTabs.match` | | The entities that get it, an entity selector. It shows only on Repositories of a registry the plugin is configured for, to people who hold `registry.tag.read` on them. |
| `entityTab` | components, APIs, resources and systems | The Images tab on the pages of entities with oci Repositories in `spec.repositories`. |
| `entityTab.match` | | The entities that get it. |
| `secretsDir` | none | The directory of the secrets registries name, one file each, such as a mounted Kubernetes Secret. Read on every use, so secrets rotate in place. Required when a registry names a secret. |
| `maxBodyBytes` | `1048576` | The largest webhook taken, in bytes, from 64 KiB to 10 MiB. A larger one is answered `413`. |
| `maxKeptBytes` | `268435456` | About how many bytes the last day's events can take, from 16 MiB to 16 GiB. They are kept in memory, and take up to about twice that on disk. Past it, the oldest published ones are dropped early. |
| `spool` | | Webhooks taken and not yet made into events, kept on disk. |
| `spool.maxItems` | `10000` | How many it keeps, from 100 to 1000000. Past it, registries are answered `503` with `Retry-After`. |
| `registries` | none | The registries, up to 50. |
| `registries[].id` | | Its id, in its webhook URL: `/api/_cap/registry.v1/registries/<id>/hooks`. Lowercase letters, digits and `-`. |
| `registries[].type` | | `harbor`, `ghcr`, `dockerhub`, `quay`, `acr`, `ecr`, `artifactory` or `distribution`. |
| `registries[].host` | the hosted registry | Its host, as images name it, such as `harbor.example.com`. Repositories' `oci://` URLs are matched on it. Left out for `ghcr.io`, `docker.io` and `quay.io`. |
| `registries[].webhookSecret` | none | The file in `secretsDir` with the secret its webhooks carry. A second line holds the old one while rotating. Without it, the registry's pushes are taken only from a forwarder. |
| `registries[].title` | its type's name | What people call it, shown on the Tags tab, such as `Harbor`. Up to 100 characters. |
| `registries[].read` | anonymous | How tags are read: a `source` and that source's block. |
| `registries[].read.source` | `none` | `none` (anonymously, as a public repository's can be), `token` (not for `ecr`) or `aws` (`ecr` only). |
| `registries[].read.token` | | Source `token`: a read-only token or password. |
| `registries[].read.token.file` | | The file in `secretsDir` with it, read on every use. |
| `registries[].read.token.username` | `token` | The user it belongs to, for a registry that wants one. |
| `registries[].read.aws` | | Source `aws`: AWS credentials from the default chain. |
| `registries[].read.aws.roleArn` | none | A role to assume first, such as one in the registry's account. Its session is `kigumi-registry-<id>`. |
| `registries[].read.aws.externalId` | none | The external ID the role's trust policy asks for. |
| `registries[].caFile` | the system's | A PEM file of certificate authorities its API is trusted by, besides the system's, for a registry on a private CA. |
| `registries[].allowedAddresses` | any | Addresses or CIDR ranges its webhooks can come from. Worth setting for Docker Hub and Quay. |

## Data

The plugin keeps, in its data directory:

- `spool/`: webhooks taken and not yet made into events. Each is written to disk before the registry is answered, so a restart loses none. Each registry's are worked on apart, so a slow one holds up no other, and a repository's stay in order.
- `events.jsonl`: the events of the last day, for `listEvents` and to tell a webhook sent again, and older ones core has yet to take. `events.jsonl.published` says how far core has them: events after it are published when the plugin starts.

See [the backup guide](../guides/backup.md).

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="registry"`, and [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `registry_webhooks_total` | counter | `registry`, `source` (`direct`, `forwarded`), `result` | Webhooks taken or refused: `accepted`, `duplicate`, `ignored`, `bad_request`, `unavailable`, or why one was refused: `bad_secret`, `bad_address` or `no_secret` |
| `registry_events_total` | counter | `registry` | Push events core took |
| `registry_events_skipped_total` | counter | `type` | Events core refused, by type. They are kept for `listEvents` but not published; the log has why |
| `registry_pushes_dropped_total` | counter | `registry`, `reason` | Pushes that made no event: `no_repository`, `archived`, `duplicate`, `unreadable` or `too_old` |
| `registry_tag_reads_total` | counter | `registry`, `result` | Reads of a repository's tags: `ok`, `cached`, `not_found`, `refused` (check `read`), `failed` or `unreachable` |
| `registry_spool_depth` | gauge | | Webhooks taken and not yet made into events: a plugin that falls behind shows here first |
| `registry_publish_backlog` | gauge | | Events made and not yet published to core. A backlog that grows means core can't take them |
| `registry_kept_bytes` | gauge | | About how many bytes the events kept take, of `maxKeptBytes` |

## Development

```sh
make build
make test
```

The sample webhooks in `testdata` follow each registry's documented payload, with made-up names and digests.
