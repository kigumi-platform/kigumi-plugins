# scm

Connects kigumi to git hosts: GitHub, GitLab, Gitea, Bitbucket Cloud, Bitbucket Data Center and Azure DevOps. It provides scm.v1.

## What it does and does not do

- Takes each host's webhooks, from the host itself or from a tool that already takes them, such as Argo Events.
- Matches each change to the catalog's Repositories by URL. A change to a repository no Repository names, or only archived ones, is dropped.
- Works out which files the change touched. When the webhook doesn't list them all, it asks the host.
- Publishes one event for each change: `scm.push.v1`, `scm.pullrequest.v1` or `scm.tag.v1`. Workflows' repository triggers start runs from them.
- Answers a Repository's pull requests and branches, and reports commit statuses to the host.

It never creates webhooks on a host. Whoever administers the host, or the forwarding tool, does that.

Events hold paths and names only: no file contents, diffs or commit messages. The plugin reads a commit message once, for the skip markers Workflows name (such as `[skip ci]`), and never keeps it.

## Quick start

1. Make a secret for the host's webhooks, and save it in a file in `secretsDir`:

   ```sh
   openssl rand -hex 32 > /etc/kigumi/scm/github-webhook
   ```

2. Configure the host in `kigumi.yml`:

   ```yaml
   plugins:
     - name: scm
       config:
         secretsDir: /etc/kigumi/scm
         hosts:
           - id: github
             type: github
             webhookSecret: github-webhook
             read:                    # the host API's read-only credential
               source: token
               token:
                 file: github-api
   ```

3. On the host, add a webhook to the repository or organisation:

   | Setting | Value |
   |---|---|
   | URL | `https://kigumi.example.com/api/_cap/scm.v1/hosts/github/hooks` |
   | Content type | `application/json` |
   | Secret | The secret from step 1 |
   | Events | Pushes and pull requests; for tags, tag pushes too |

4. Name the repository in a `Repository` entity whose `spec.url` is its URL. Changes to it now publish events.

## Tabs

A git Repository's page gets two tabs:

- **Pull requests**: open ones by default, or closed and merged, or all, newest first, each with its checks, branches, author and when it was last updated, linking to the host. Checks are the head commit's statuses together, the newest of each context: Failing when one failed, Running while one runs, Passing when all passed. They are commit statuses, such as kigumi's own (`reportStatus`) and most CI's; GitHub's check runs (GitHub Actions) aren't among them.
- **Branches**: the default branch first, each with when its newest commit was made; its name links to it on the host.

An entity kept in repositories, such as a component in a monorepo, gets a **Pull requests** tab too: for each Repository in its `spec.repositories` (up to 5), the pull requests that change a file in its `path`, of the newest 100.

They're read from the host with the `read` credential, as the person looking, who needs `scm.pullrequest.read` on the Repository. A person without it doesn't see the tabs. Answers are kept for a minute, or until a webhook of a change to the Repository comes, so a busy page doesn't spend the host's rate limit. Without `apiToken`, only public repositories can be read.

## Hosts

Each host signs its webhooks its own way. The plugin checks it before it reads the body.

| Type | How its webhooks are checked | Its event header |
|---|---|---|
| `github` | HMAC-SHA256 of the body, `X-Hub-Signature-256` | `X-GitHub-Event` |
| `gitea` | HMAC-SHA256 of the body, `X-Gitea-Signature` | `X-Gitea-Event` |
| `bitbucket-cloud` | HMAC-SHA256 of the body, `X-Hub-Signature` | `X-Event-Key` |
| `bitbucket-datacenter` | HMAC-SHA256 of the body, `X-Hub-Signature` | `X-Event-Key` |
| `gitlab` | The secret token, `X-Gitlab-Token` | `X-Gitlab-Event` |
| `azure-devops` | A token in `X-Scm-Token`, an allowed address, and sent in the last 10 minutes | in the body |

SHA-1 signatures are refused. Only `sha256=` is taken.

Azure DevOps can't sign its webhooks. Add a header `X-Scm-Token: <the secret>` to its service hook, and list its addresses in `allowedAddresses`. Where that isn't enough, take its webhooks with a forwarder that checks them better, such as one behind your own gateway.

### Rotating a secret

Put the new secret on the first line of its file and the old one on the second. The plugin reads the file on every webhook, so both work at once. Change the secret on the host, then remove the old line.

## Forwarders

A tool that already takes the host's webhooks, such as Argo Events or Tekton Triggers, can pass them on instead. It posts the body as the host sent it, with the host's event header and delivery id header, to:

```
POST https://kigumi.example.com/api/_cap/scm.v1/hosts/<id>/events
Authorization: Bearer <a token of the forwarder's service account>
```

The service account needs `scm.event.create`. Holding it starts every repository trigger's runs, so grant it to the forwarder alone.

With a `read` credential, the plugin checks each change with the host before it answers. The commit must be there, and be the branch's newest for a push, or the pull request's head. A change the host doesn't confirm is `422 not_confirmed` and audited. A host that can't be reached is `503`, for the forwarder to try again.

The same change heard both ways, straight and forwarded, is one change.

## Answers

| The plugin answers | When | The host or forwarder |
|---|---|---|
| `202`, `received` | It kept the webhook | Is done |
| `202`, `duplicate` | It took this delivery or change already | Is done |
| `202`, `ignored` | No trigger uses the event, such as `ping` or `issues` | Is done |
| `401` / `403` | The signature, token or address is wrong | Fix the secret |
| `413` | The body is over `maxBodyBytes` | Raise it, or send smaller webhooks |
| `503`, `Retry-After` | The spool is full, or a forwarded change can't be checked yet | Tries again |

Refused webhooks are recorded in the audit log as `scm.webhook.refuse`, one event a minute for each address and reason.

## Permissions

| Permission | On | Who needs it |
|---|---|---|
| `scm.event.create` | | A forwarder's service account, to pass a host's webhooks on |
| `scm.event.read` | | Whoever reads the event log, such as the workflows plugin |
| `scm.pullrequest.read` | a Repository | People, to see its Pull requests and Branches tabs and a component's Pull requests tab |
| `scm.status.create` | a Repository | A trigger's service account, for `reportStatus` |

The plugin reads the Repository a webhook names from the catalog as itself. On a closed catalog, grant it `catalog.entity.read` on Repositories; with [permission-rbac](../permission-rbac/README.md):

```yaml
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: scm-reads-repositories}
spec:
  role: plugin-reader          # a Role with catalog.entity.read
  plugins: [scm]
  resources: {types: [catalog-entity], kinds: [repository]}
```

Without it, every webhook is dropped as `no_repository`.

## Configuration

| Key | Default | Description |
|---|---|---|
| `repositoryTabs` | | The Pull requests and Branches tabs on a Repository's page. |
| `repositoryTabs.match` | git Repositories | The entities that get the tabs, an entity selector. They show only on Repositories of a host scm is configured for, to people who hold `scm.pullrequest.read` on them. |
| `entityTab` | | The Pull requests tab on the pages of entities kept in repositories, such as components: the pull requests that change their folder. |
| `entityTab.match` | components, APIs, resources and systems | The entities that get the tab, an entity selector. It shows on those whose `spec.repositories` names a Repository of a configured host that the person holds `scm.pullrequest.read` on. |
| `secretsDir` | none | The directory of the secrets hosts name, one file each, such as a mounted Kubernetes Secret. Read on every use, so secrets rotate in place. Required when a host names a secret. |
| `maxBodyBytes` | `10485760` | The largest webhook taken, in bytes, from 64 KiB to 25 MiB. A larger one is answered `413`. |
| `maxKeptBytes` | `268435456` | About how many bytes the last day's events can take, from 16 MiB to 16 GiB. They are kept in memory, and take up to about twice that on disk. Past it, the oldest published ones are dropped early. |
| `spool` | | Webhooks taken and not yet made into events, kept on disk. |
| `spool.maxItems` | `10000` | How many it keeps, from 100 to 1000000. Past it, hosts are answered `503` with `Retry-After`. |
| `hosts` | none | The git hosts, up to 50. |
| `hosts[].id` | | Its id, in its webhook URL: `/api/_cap/scm.v1/hosts/<id>/hooks`. Lowercase letters, digits and `-`. |
| `hosts[].type` | | `github`, `gitlab`, `gitea`, `bitbucket-cloud`, `bitbucket-datacenter` or `azure-devops`. |
| `hosts[].title` | its type's name | What people call it, at most 100 characters, as the tabs' links say: "Open on GitHub". Set it for a host people know by another name, such as `GitHub Enterprise`. |
| `hosts[].baseUrl` | the hosted service | Where it is. Leave it out for github.com, gitlab.com, bitbucket.org and dev.azure.com. Required for Gitea and Bitbucket Data Center. |
| `hosts[].webhookSecret` | none | The file in `secretsDir` with the secret its webhooks are signed with; GitLab's and Azure DevOps' token. A second line holds the old one while rotating. Without it, the host's changes are taken only from a forwarder. |
| `hosts[].read` | anonymous | The host API's read-only credential: a `source` and that source's block. Used for the files a change touched, to check forwarded changes, and for pull requests and branches. Scopes: GitHub contents and pull requests read, GitLab `read_api`, Bitbucket repository read, Azure DevOps Code read. |
| `hosts[].read.source` | `none` | `none` (public repositories are read anonymously) or `token`. |
| `hosts[].read.token` | | Source `token`: a read-only token. |
| `hosts[].read.token.file` | | The file in `secretsDir` with it, read on every use. |
| `hosts[].status` | none | A credential that can write commit statuses, for Workflows' `reportStatus`. Kept apart from `read`, so that one stays read-only. |
| `hosts[].status.source` | `none` | `none` (`reportStatus` is refused) or `token`. |
| `hosts[].status.token` | | Source `token`: a token that can write commit statuses. |
| `hosts[].status.token.file` | | The file in `secretsDir` with it, read on every use. |
| `hosts[].caFile` | the system's | A PEM file of the certificate authorities to trust for its API as well as the system's, such as the private CA of a self-hosted GitHub Enterprise, GitLab or Gitea. Not a secret: a path, not a file in `secretsDir`. |
| `hosts[].allowedAddresses` | any | Addresses or CIDR ranges its webhooks can come from. Required for Azure DevOps. |
| `hosts[].verifyForwarded` | `true` | Check changes a forwarder passes on with the host before taking them. Needs `read`. |

## Data

The plugin keeps, in its data directory:

- `spool/`: webhooks taken and not yet made into events. Each is written to disk before the host is answered, so a restart loses none. Each host's are worked on apart, so a slow one holds up no other, and a repository's stay in order.
- `events.jsonl`: the events of the last day, for `listEvents` and to tell a webhook sent again, and older ones core has yet to take. `events.jsonl.published` says how far core has them: events after it are published when the plugin starts. A change with more files than core takes in one event (16 KiB) is published without them, `filesComplete` false; `listEvents` has them all, up to 1 MiB.

See [the backup guide](../guides/backup.md).

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="scm"`, and [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too. Its calls to hosts are also `http_client_request_duration_seconds`.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `scm_webhooks_total` | counter | `host`, `source` (`direct`, `forwarded`), `result` | Webhooks taken or refused: `accepted`, `duplicate`, `ignored`, `unavailable`, `not_confirmed`, or why one was refused: `bad_signature`, `bad_address`, `no_secret` or `stale` |
| `scm_events_total` | counter | `host`, `type` | Events core took |
| `scm_events_skipped_total` | counter | `type` | Events core refused, by type. They are kept for `listEvents` but not published; the log has why |
| `scm_changes_dropped_total` | counter | `host`, `reason` | Changes that made no event: `no_repository`, `archived`, `duplicate`, `unreadable` or `too_old` |
| `scm_spool_depth` | gauge | | Webhooks taken and not yet made into events: a plugin that falls behind shows here first |
| `scm_publish_backlog` | gauge | | Events made and not yet published to core. A backlog that grows means core can't take them |
| `scm_kept_bytes` | gauge | | About how many bytes the events kept take, of `maxKeptBytes` |
| `scm_enrich_duration_seconds` | histogram | `host`, `result` (`ok`, `failed`) | How long asking a host for the files a change touched took |

## Development

```sh
make build
make test
```

The sample webhooks in `testdata/payloads` were recorded from real hosts by go-scm, under its license there.
