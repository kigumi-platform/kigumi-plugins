# scm

Connects kigumi to your git hosts. A push, tag or pull request can start a Workflow. A repository's page in the catalog shows its pull requests and branches.

It works with GitHub, GitLab, Gitea, Bitbucket Cloud, Bitbucket Data Center and Azure DevOps.

| You want to | Read |
|---|---|
| Start a run when code changes | [Quick start](#quick-start) |
| Set up the webhook in your git host | [Hosts](#hosts) |
| See pull requests in the catalog | [Pull requests and branches](#pull-requests-and-branches) |
| Pass webhooks on from Argo Events or Tekton | [Forwarders](#forwarders) |
| Find out why a push did nothing | [If a change starts nothing](#if-a-change-starts-nothing) |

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

4. Add a `Repository` entity to the catalog, with the repository's URL as its `spec.url`. Changes to it now publish events.

5. Start runs from them with a [Workflow trigger](../workflows/docs/triggers.md).

The plugin never creates webhooks on a host. You or whoever runs the host does that.

## What makes an event

Each change makes one event: `scm.push.v1`, `scm.pullrequest.v1` or `scm.tag.v1`. A change to a repository that no `Repository` in the catalog names, or only archived ones, makes none.

**Events have paths and names only.** They have no file contents, diffs or commit messages. The plugin looks in the commit message for the skip markers your Workflows name, such as `[skip ci]`, and doesn't keep it.

**The changed files** come from the webhook. If it doesn't list them all, the plugin asks the host.

## Pull requests and branches

A git Repository's page has two tabs:

- **Pull requests:** the open ones, newest first. You can also show closed and merged ones, or all.
- **Branches:** the default branch first, each with the time of its newest commit.

An entity kept in repositories, such as a component in a monorepo, has a **Pull requests** tab too. It shows the pull requests that change a file in the entity's folder. It looks at the newest 100 of each repository, and at the first 5 repositories in `spec.repositories`.

**Checks** show the commit statuses of the newest commit, as Failing, Running or Passing. GitHub's check runs, which GitHub Actions uses, aren't included.

**To see the tabs,** people need `scm.pullrequest.read` on the Repository. The plugin reads from the host with its own [credential](#credentials-for-the-hosts-api), so kigumi's permissions decide who sees what, not the host's.

Answers are kept for a minute, or until the host sends a webhook about the repository.

## Hosts

The plugin checks each webhook before it reads the body.

| Type | How it is checked | Event header |
|---|---|---|
| `github` | Signature in `X-Hub-Signature-256` | `X-GitHub-Event` |
| `gitea` | Signature in `X-Gitea-Signature` | `X-Gitea-Event` |
| `bitbucket-cloud` | Signature in `X-Hub-Signature` | `X-Event-Key` |
| `bitbucket-datacenter` | Signature in `X-Hub-Signature` | `X-Event-Key` |
| `gitlab` | The secret token in `X-Gitlab-Token` | `X-Gitlab-Event` |
| `azure-devops` | See below | None: it is in the body |

A signature is the HMAC-SHA256 of the body. SHA-1 signatures are refused.

**Azure DevOps can't sign webhooks,** so three things are checked instead:

1. The secret. Add a header `X-Scm-Token: <the secret>` to its service hook.
2. The address. List its addresses in `allowedAddresses`: you must, to take its webhooks.
3. The time. It must be sent in the last 10 minutes.

If that isn't enough for you, use a forwarder that checks more, such as one behind your own gateway.

### Change a secret

1. Put the new secret on the first line of its file, and the old one on the second. Both now work, without a restart.
2. Change the secret on the host.
3. Remove the old line.

### Credentials for the host's API

| Option | Used for | Give it |
|---|---|---|
| `read` | The files a change touched, the tabs, and checks of forwarded changes | Read access only. GitHub: contents and pull requests. GitLab: `read_api`. Bitbucket: repository read. Azure DevOps: Code read. |
| `status` | The commit statuses of Workflows with `reportStatus` | Write access to commit statuses. |

They are separate so that `read` can stay read-only. Without `read`, only public repositories can be read. Without `status`, `reportStatus` is refused.

## Forwarders

If a tool such as Argo Events or Tekton Triggers already gets the host's webhooks, it can pass them on. It posts the body exactly as the host sent it, with the host's event and delivery id headers:

```
POST https://kigumi.example.com/api/_cap/scm.v1/hosts/<id>/events
Authorization: Bearer <a token of the forwarder's service account>
```

> [!WARNING]
> The service account needs `scm.event.create`. Whoever has it can start the runs of every repository trigger, so grant it only to the forwarder.

**With a `read` credential,** the plugin checks each change with the host first. For a push, the commit must be the branch's newest. For a pull request, it must be its head, and for a tag, the tag's commit. Closed and merged pull requests only have to exist, and deleted branches and tags aren't checked.

**Without `read`, or with `verifyForwarded: false`,** nothing is checked, so the forwarder must check the host's signature itself.

You can use a webhook and a forwarder at once. The same change is one event.

## If a change starts nothing

Look at what the host got as an answer:

| Answer | Means | Do this |
|---|---|---|
| `202`, `received` | Taken. | See below. |
| `202`, `duplicate` | It came before. | Nothing. |
| `202`, `ignored` | No trigger uses this event, such as `ping` or `issues`. | Nothing. |
| `400` | Forwarded, and not this host's webhook. | Pass the body and headers on unchanged. |
| `401` | The signature or token is wrong, or its file can't be read. | Check both. |
| `403` | The address isn't in `allowedAddresses`. For a forwarder: no `scm.event.create`. | Add it. |
| `413` | Larger than `maxBodyBytes`. | Raise it, or send smaller webhooks. |
| `422`, `not_confirmed` | Forwarded, and the host doesn't confirm the change. | Check who sent it. A newer push can also cause this. |
| `503` | Too many webhooks wait, or a forwarded change can't be checked now. | The sender should try again. |

If it was taken, look at `scm_changes_dropped_total`. `no_repository` means that no `Repository` has this URL, or that the plugin can't read it ([Permissions](#permissions)).

**Refused webhooks** are in the audit trail as `scm.webhook.refuse`, at most one a minute for each address and reason. Forwarded webhooks are there as `scm.event.create`.

## Permissions

| Permission | On | Who needs it |
|---|---|---|
| `scm.event.create` | | A forwarder's service account, and nobody else. |
| `scm.event.read` | | Whoever reads the event log, such as the workflows plugin. |
| `scm.pullrequest.read` | a Repository | People who look at pull requests and branches. |
| `scm.status.create` | a Repository | A trigger's service account, for `reportStatus`. |

**The plugin itself** must be able to read Repositories. If your catalog is closed, grant it `catalog.entity.read` with [permission-rbac](../permission-rbac/README.md). Without this, every webhook is dropped as `no_repository`:

```yaml
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: scm-reads-repositories}
spec:
  role: plugin-reader          # a Role with catalog.entity.read
  plugins: [scm]
  resources: {types: [catalog-entity], kinds: [repository]}
```

## Configuration

| Key | Default | Description |
|---|---|---|
| `repositoryTabs` | | The [Pull requests and Branches tabs](#pull-requests-and-branches) on a Repository's page. |
| `repositoryTabs.match` | git Repositories | The entities that get them: an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors). |
| `entityTab` | | The Pull requests tab of entities kept in repositories, such as components. |
| `entityTab.match` | components, APIs, resources and systems | The entities that get it. |
| `secretsDir` | none | The directory with the hosts' secrets, one file each, such as a mounted Kubernetes Secret. Required when a host names a secret. Files are read on every use. |
| `maxBodyBytes` | `10485760` | The largest webhook taken, 64 KiB to 25 MiB. |
| `maxKeptBytes` | `268435456` | About how much memory the last day's events can take, 16 MiB to 16 GiB, and up to twice that on disk. Past it, the oldest published events are dropped early. |
| `spool` | | Webhooks waiting to become events, on disk. |
| `spool.maxItems` | `10000` | How many can wait, 100 to 1000000. Past it, the answer is `503`. |
| `hosts` | none | The git hosts, up to 50. |
| `hosts[].id` | | Its id, in its webhook URL: `/api/_cap/scm.v1/hosts/<id>/hooks`. Lowercase letters, digits and `-`. |
| `hosts[].type` | | `github`, `gitlab`, `gitea`, `bitbucket-cloud`, `bitbucket-datacenter` or `azure-devops`. |
| `hosts[].title` | its type's name | The name people see in links such as "Open on GitHub", up to 100 characters. |
| `hosts[].baseUrl` | the hosted service | Its address. Required for Gitea, Bitbucket Data Center and any host you run yourself. |
| `hosts[].webhookSecret` | none | The file in `secretsDir` with the [webhook secret](#change-a-secret). Without it, changes are taken only from a [forwarder](#forwarders). |
| `hosts[].read` | anonymous | The [credential to read from the host](#credentials-for-the-hosts-api). |
| `hosts[].read.source` | `none` | `none` or `token`. |
| `hosts[].read.token` | | Source `token`: a read-only token. |
| `hosts[].read.token.file` | | The file in `secretsDir` that has it. |
| `hosts[].status` | none | The [credential to write commit statuses](#credentials-for-the-hosts-api). |
| `hosts[].status.source` | `none` | `none` or `token`. |
| `hosts[].status.token` | | Source `token`: a token that can write commit statuses. |
| `hosts[].status.token.file` | | The file in `secretsDir` that has it. |
| `hosts[].caFile` | the system's | A PEM file with your private CA, trusted besides the system's. A path, not a file in `secretsDir`. |
| `hosts[].allowedAddresses` | any | The addresses or CIDR ranges its webhooks can come from. Required to take Azure DevOps' webhooks. |
| `hosts[].verifyForwarded` | `true` | Check a [forwarded](#forwarders) change with the host first. Needs `read`. |

## Data

In its [database](../../kigumi/docs/configuration/database.md), the plugin keeps:

- **Webhooks waiting to become events.** Each is kept before the host gets its answer, so a restart loses none. A slow host doesn't hold up the others, and each repository's changes stay in order.
- **The last day's events,** and which of them kigumi has. The rest are published when the plugin starts.

An event can have 16 KiB. A change with more files than fit is published without them, with `filesComplete` false. `listEvents` has them all, up to 1 MiB.

While the database is down, a host gets `503` for its webhooks. Not every host sends them again by itself: on GitHub, redeliver them from the webhook's page.

See [Backing up the plugins](../guides/backup.md).

## Metrics

kigumi adds these to `/_kigumi/metrics` with `plugin="scm"`, together with [the SDK's metrics](../sdk/README.md#the-sdks-metrics). Requests to hosts are in `http_client_request_duration_seconds`.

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

The plugin provides `scm.v1`. The sample webhooks in `testdata/payloads` were recorded from real hosts by go-scm, under its license there.
