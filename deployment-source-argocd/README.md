# deployment-source-argocd

Shows what [Argo CD](https://argo-cd.readthedocs.io) has live on the [Deployments](../deployments/README.md) tab: the version, its health, whether it matches git, and what was live before.

It only reads. Deploys and rollbacks stay in git, or in a [workflow](../workflows/README.md).

## Quick start

1. Make a token that can only read applications. [Set up Argo CD](docs/setup.md) shows how.
2. Save it in a file, such as `/etc/kigumi/argocd/prod`.
3. Add the plugin:

```yaml
plugins:
  - name: deployment-source-argocd
    run: ./kigumi-plugins/deployment-source-argocd/bin/deployment-source-argocd
    config:
      secretsDir: /etc/kigumi/argocd
      servers:
        - id: prod
          url: https://argocd.example.com
          read:
            source: token
            token: {file: prod}
      apps:
        - match: {kinds: [instance]}
          app: "{name}"                       # the application's name
          projects: ["{spec.owner|name}"]     # the Argo CD project it must be in
```

Now the instance `receipts-prod`, owned by `group:default/payments`, shows the application `receipts-prod` of the project `payments`.

Grant the plugin what it reads, and people the deployments: see [Permissions](#permissions).

## Which application an entity shows

`apps` is a list of rules. The first one whose `match` selects the entity is used, and it gives one application. `app`, `server`, `projects` and `image` are [templates](../guides/expressions.md) of the entity's fields.

```yaml
apps:
  - match: {kinds: [instance]}
    app: "{spec.instanceOf|name}-{spec.environment|name}"
    server: "{spec.environment|name}"         # one Argo CD for each environment
    projects: ["{spec.owner|name}", "shared-*"]
  - match: {kinds: [component]}               # an app of apps
    app: "{name}"
    server: prod
    projects: ["{spec.owner|name}"]
```

### An application with another name

Name it on the entity:

```yaml
metadata:
  annotations:
    kigumi/app.deployment-source-argocd: payments-legacy
```

- If you run the plugin under another name, the annotation ends in that name.
- If several namespaces have an application of that name, write `<namespace>/<name>`.
- The entity's page shows whether the application was found.

### Projects are the limit

Teams choose their entities' names and annotations. Without a limit, a team could name an entity after another team's application and see its deployments.

So every rule has `projects`. The entity shows only an application in one of them, whether the rule or the annotation names it. Use a field the team can't choose freely, such as its owner. `*` allows every project, which fits when everyone may see all deployments.

## Which version it shows

| `version` | Shows |
|---|---|
| `image` | The tag of the image that runs, such as `1.4.2`. The default. |
| `chart` | The Helm chart's version |
| `revision` | The commit |

**With several images,** such as a sidecar's, the plugin takes the one whose name ends in the entity's, its component's or the application's name. For any other, set `image`:

```yaml
image: "ghcr.io/acme/{spec.instanceOf|name}-server"
```

**During a rollout** both the old and the new version run, and both show.

**Older deployments** often show the commit instead. Argo CD keeps which images run now, but for older deployments only what was synced. It then has a version only if the application sets the image with Kustomize or a Helm parameter `image.tag`, or deploys a chart.

## Images

What is live also tells which images it runs, sidecars included. kigumi can then find [the software in them](../registry/docs/software.md). Argo CD keeps an image as the cluster names it, often by its tag.

## Out of sync

If what is live isn't what is declared, the version is marked `out of sync`:

- **With `Not deployed yet: 8f3a1c2`:** git, or the chart, has a newer version, but nobody synced it. This is normal if you turned automated sync off.
- **Without it:** someone changed the cluster by hand, or a sync didn't apply everything.

The version stays the one that runs. The new one gets a row when someone syncs it in Argo CD.

## What it doesn't show

- **Failed deployments before the last one.** Argo CD keeps only its last operation, and the deployments that succeeded.
- **Syncs of some resources only,** and dry runs. Argo CD leaves them out of its history too.
- **More history than Argo CD keeps,** 10 deployments unless the application sets `revisionHistoryLimit`.
- **The steps of a canary.** A paused rollout shows as progressing.

## How fresh it is

Changes show in about a second. The plugin keeps a stream open to each Argo CD. Every 5 minutes it checks that it missed nothing.

**Behind a proxy,** make sure it doesn't hold back responses, as nginx does by default. If it does, the condition `ArgoCDReachable` says so.

An open tab updates at once for the entity's owners. For others it updates within 5 minutes, or when they reload.

**If an Argo CD is away** for more than 30 seconds, its section on the tab says so. The other Argo CDs still show.

## Permissions

**People** see an entity's deployments when they can read the entity and hold `deployment-source.history.read` on it. They need no account in Argo CD. They see who started a deployment and why it failed, never an application's values or logs.

**The plugin** needs `catalog.entity.read` on the entities whose deployments show, and on what these refer to. Give it a service account with `serviceAccount`, or grant the plugin itself: `plugins: [deployment-source-argocd]` in a RoleBinding.

**The token** needs only `applications, get`. See [Set up Argo CD](docs/setup.md).

## Configuration

| Key | Default | Description |
|---|---|---|
| `secretsDir` | required | The directory with the tokens, one file each, such as a mounted Kubernetes Secret. Files are read on every use. |
| `servers` | required | The Argo CDs to read, up to 20 |
| `servers[].id` | required | The server's id: lowercase letters, digits and `-` |
| `servers[].title` | `Argo CD` | What the tab calls it. With several servers, the default has the id too. |
| `servers[].url` | required | The address of its API server. Use `https`: with `http`, the token travels readable. |
| `servers[].publicUrl` | `url` | The address people open it at, if it is another one |
| `servers[].caFile` | the system's | A PEM file with your private CA, or with Argo CD's own certificate. A path, not a file in `secretsDir`. |
| `servers[].projects` | all the token can read | Read only the applications of these projects |
| `servers[].read.source` | required | `token` |
| `servers[].read.token.file` | required | The file in `secretsDir` with the token |
| `apps` | required | [Which application an entity shows](#which-application-an-entity-shows), up to 50 rules |
| `apps[].match` | required | The entities the rule is for, an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors) |
| `apps[].app` | required | The application's name, or `<namespace>/<name>` |
| `apps[].server` | the only one | The id of its server. Required with several servers. |
| `apps[].projects` | required | The projects the application can be in, `*` for any characters |
| `apps[].version` | `image` | [What the version is](#which-version-it-shows) |
| `apps[].image` | found by its name | The image whose tag is the version, without the tag. `*` stands for any characters. |

## Is it working?

The Status page shows these conditions:

| Condition | If it is false |
|---|---|
| `ArgoCDReachable` | A server is away, or refuses the token. The message says which and why. |
| `ApplicationsFound` | A token works but reads no applications. Its permission is likely missing. |
| `Watching` | Changes to entities can't be heard, such as while core restarts. |

If an entity shows nothing, check the name its rule makes, then the application's project. The metric `deployment_source_argocd_entities` counts how many entities have no application.

### Metrics

| Metric | Labels | Meaning |
|---|---|---|
| `deployment_source_argocd_server_up` | `server` | 1 while the Argo CD answers |
| `deployment_source_argocd_server_watching` | `server` | 1 while changes are heard as they happen |
| `deployment_source_argocd_applications` | `server` | The applications read |
| `deployment_source_argocd_last_sync_timestamp_seconds` | `server` | When the applications were last checked to be complete |
| `deployment_source_argocd_entities` | `result` | Entities the rules select. `result` is `found`, `missing`, `ambiguous` or `unmatched`. |

`unmatched` means the rule gave no name or no server, such as when a field it uses is empty. Entities of an Argo CD that is away aren't counted.

## Development

```sh
make build
make test
```

The tests run against a fake Argo CD. To check against a real one, see [Set up Argo CD](docs/setup.md#test-against-a-real-argo-cd).
