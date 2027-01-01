# dependencytrack

Shows which third-party software in each entity breaks your license and other policies, from [OWASP Dependency-Track](https://dependencytrack.org/). It works with Dependency-Track 4 and 5.

It reads the results of the version that runs, so a fix counts once it is deployed.

What it reads is used in three places:

| Where | What |
|---|---|
| The entity's page | A card and a tab, **Dependency-Track** |
| [security](../security/README.md) | The vulnerabilities that Dependency-Track found, next to those of other tools |
| [scorecards](../scorecards/README.md) | [Facts](#facts) for your standards, such as "no forbidden licenses" |

It only reads. Your CI uploads the SBOMs, as before.

## Quick start

1. In Dependency-Track, make a team with the permissions `VIEW_PORTFOLIO`, `VIEW_VULNERABILITY` and `VIEW_POLICY_VIOLATION`, and nothing else. Put its API key in a file, such as `secrets/dependencytrack-key`.
2. Look at how your projects are named. Here, they are the team and the service: `payments-checkout`. Each release has a version of its own, named as the one you deploy.
3. Add the plugin, with a rule that makes the name from the entity:

   ```yaml
   plugins:
     - name: dependencytrack
       run: ./kigumi-plugins/dependencytrack/bin/dependencytrack
       config:
         secretsDir: ./secrets
         servers:
           - id: main
             url: https://dependencytrack.example.com
             read: {source: token, token: {file: dependencytrack-key}}
         projects:
           - match: {kinds: [component]}
             project: "{spec.owner|name}-{name}"
             limits: ["{spec.owner|name}-*"]
   ```

4. Grant [the permissions](#permissions).

Now the component `checkout`, owned by `group:default/payments`, shows the project `payments-checkout`.

If people open Dependency-Track at another address than its API, such as with separate containers for each, set `url` to the API's and `publicUrl` to the other one.

## Which version it shows

An entity shows the versions that run, as its deploy tools tell. These are plugins that provide `deployment-source.v1`, such as [deployment-source-argocd](../deployment-source-argocd/README.md).

| The entity | Shows |
|---|---|
| An instance, such as checkout in production | The version deployed there |
| A component with instances | Each version that runs, and where |
| A component that is deployed without instances | The version deployed |
| Something that isn't deployed, such as a library | The project's latest version |

A version is found by its name:

1. The deployed version, such as `1.4.0`. `v1.4.0` is the same one.
2. If there is none and the deployment has one image, that image's tag.

If Dependency-Track doesn't have the version that runs, the page tells so. It never shows the results of another version in its place.

### One version only

Some companies always upload to one version, such as `main`. Name it in the rule:

```yaml
projects:
  - match: {kinds: [component]}
    project: "{name}"
    version: main
    limits: ["*"]
```

Then it shows that version, whatever runs.

## Whose project it is

`projects` is a list of rules. The first one whose `match` selects the entity is used. `project`, `version`, `limits` and `server` are [templates](../guides/expressions.md) of the entity's fields. An instance has the project of its component.

An entity without a project has no card and no tab.

### An entity with another project

Give the name on the entity:

```yaml
metadata:
  annotations:
    kigumi/project.dependencytrack: payments-old-checkout
```

- If you run the plugin under another name, the annotation ends in that name.
- The entity's page shows whether the project was found.

### Limits

Teams choose their entities' names and annotations. Without a limit, a team could name another team's project and see its problems.

So every rule has `limits`: the names a project can have, where `*` stands for any characters. Use a field the team can't choose freely, such as its owner. `["*"]` allows every project, which fits when everyone may see all of them.

A project outside the limits is never asked for. People see the same message as for a project that isn't there.

## What it shows

For each version:

- **Policy violations,** with the component, its license and the policy. A policy's state in Dependency-Track is how bad it is: `Fail` is a violation, `Warn` a warning and `Inform` only information.
- **Components,** and how many of them have a newer version.
- **Critical and high vulnerabilities,** as numbers. The vulnerabilities themselves are in the security plugin.

Violations that somebody approved or suppressed in Dependency-Track aren't shown.

### Vulnerabilities

The security plugin gets each vulnerability of the versions that run, with what was decided about it in Dependency-Track:

| In Dependency-Track | In kigumi |
|---|---|
| Not affected | Not affected |
| False positive | False positive |
| Resolved | Fixed |
| Suppressed, in another state | Accepted |

The analysis details become the reason.

### SBOMs of images

Make SBOMs of the container images you deploy, not only of the code. They have the software of the operating system too. Tools such as Syft and Trivy can make them.

The security plugin then knows the image as scanned. For an SBOM of only the code, it still shows the service's vulnerabilities, but counts the image as not scanned until another tool scans it. Dependency-Track shows which one it is as the project's classifier: `Container` is an image.

### Facts

For [scorecards](../scorecards/README.md):

| Fact | Type | Meaning |
|---|---|---|
| `licenses.violations` | number | Components with a license that a policy forbids |
| `licenses.warnings` | number | Components with a license that a policy warns of |
| `licenses.checkedAt` | time | When the SBOM was uploaded, the oldest when several versions run |

Facts are empty until every version that runs has an SBOM.

A scorecard with your standard for licenses can look like this:

```yaml
apiVersion: scorecard.kigumi/v1
kind: Scorecard
metadata: {name: licenses, namespace: kigumi-system, title: Licenses}
spec:
  owner: admins
  match: {kinds: [component], types: [service]}
  method: score
  scale: {preset: letters}
  checks:
    - id: checked
      title: Its licenses are checked
      weight: 1
      expression: facts.licenses.checkedAt != null
      message: Upload an SBOM to Dependency-Track in the build.
    - id: allowed
      title: No forbidden licenses
      weight: 2
      expression: facts.licenses.violations == 0
      message: Replace the components its Dependency-Track tab lists as violations.
```

## How fresh it is

Each project is read every hour, and when something is deployed. With a webhook, kigumi also reads it as soon as an SBOM is processed or somebody decides about a problem.

1. Make a long random secret and put it in a file in `secretsDir`, such as `dependencytrack-webhook`.
2. Name the file in the config: `webhookSecret: dependencytrack-webhook`.
3. In Dependency-Track, add an alert, as below. Its destination is this address, where `main` is the server's `id`:

   ```
   https://kigumi.example.com/api/_cap/security-source.v1@dependencytrack/tools/main/hooks
   ```

4. Choose the groups `BOM_PROCESSED`, `POLICY_VIOLATION` and `PROJECT_AUDIT_CHANGE`.

**Version 5** signs its webhooks. Put the secret in its secret store and choose it as the alert's signing secret. If kigumi has a private address, allow it on the Dependency-Track server, such as with `DT_OUTBOUND_ALLOWED_DESTINATIONS=10.0.0.0/8`.

**Version 4** can't sign. Set the alert's token to the secret and the token header to `X-Webhook-Token`. The secret is then sent each time, so use an `https` address. Its `BOM_PROCESSED` webhook carries the whole SBOM: kigumi takes up to 32 MiB.

To change the secret, put the new one on the file's first line and keep the old one on the second. Change it in Dependency-Track, then remove the second line.

If Dependency-Track is away, the last results stay for a day.

## Permissions

| Who | Needs | On |
|---|---|---|
| People | `dependencytrack.project.read` | The entities whose policy violations they see |
| This plugin | `catalog.entity.read` | The entities its rules select, their Instances, Environments and Repositories, and those that the templates name, such as the group in `spec.owner` |
| This plugin | `deployment-source.history.read` | The entities its rules select, and their instances |
| This plugin | `registry.tag.read` | Repositories, to find the image of a version |
| This plugin | `registry.image.read` | Everything, to find the digest of an image |
| The security plugin | `security-source.finding.read` | The same |

With [permission-rbac](../permission-rbac/README.md):

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: licenses}
spec:
  rules:
    - effect: allow
      plugins: [dependencytrack]
      permissions: [catalog.entity.read, deployment-source.history.read]
      resources: {types: [catalog-entity], kinds: [component, instance, environment, repository, group]}
    - effect: allow
      plugins: [dependencytrack]
      permissions: [registry.tag.read]
      resources: {types: [catalog-entity], kinds: [repository]}
    - effect: allow
      plugins: [dependencytrack]
      permissions: [registry.image.read]
    - effect: allow
      plugins: [security]
      permissions: [security-source.finding.read]
      resources: {types: [catalog-entity], kinds: [component, instance]}
    - effect: allow
      subjects: ["group:default/developers"]
      permissions: [dependencytrack.project.read]
      resources: {types: [catalog-entity]}
```

Without the [registry](../registry/README.md) plugin, leave out the two `registry` permissions.

## Configuration

| Key | Default | Description |
|---|---|---|
| `secretsDir` | required | The directory with the API keys and webhook secrets, one file each, such as a mounted Kubernetes Secret. Files are read on every use. |
| `servers` | required | The Dependency-Tracks to read, up to 20 |
| `servers[].id` | required | The server's id: lowercase letters, digits and `-`. It is in the webhook's address. |
| `servers[].title` | `Dependency-Track` | What people see. With several servers, the default has the id too. |
| `servers[].url` | required | The address of the API, without `/api`. Use `https`: with `http`, the API key travels readable. |
| `servers[].publicUrl` | `url` | The address people open, when it is another one |
| `servers[].caFile` | the system's | A PEM file with your private CA |
| `servers[].webhookSecret` | none | The file in `secretsDir` with [the webhook's secret](#how-fresh-it-is). Without it, no webhook is taken. |
| `servers[].read.source` | required | `token` |
| `servers[].read.token.file` | required | The file in `secretsDir` with the API key |
| `projects` | required | [Whose project it is](#whose-project-it-is), up to 50 rules |
| `projects[].match` | required | The entities the rule is for, an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors) |
| `projects[].project` | required | The project's name |
| `projects[].version` | what runs | [The one version to show](#one-version-only), whatever runs |
| `projects[].server` | the only one | The id of the server with the project. Required with several servers. |
| `projects[].limits` | required | [The names allowed](#limits), one or more patterns |
| `policies.enabled` | `true` | Whether to show the card and tab and give the facts |
| `findings.enabled` | `true` | Whether to give vulnerabilities to the security plugin |

## Is it working?

The Status page shows these conditions:

| Condition | If it is false |
|---|---|
| `DependencyTrackReachable` | A server is away, or refuses the API key. The message has the reason. |
| `Watching` | Changes to entities can't be heard, such as while core restarts. |

If an entity shows nothing:

- **Compare the name** that its rule makes with the project's in Dependency-Track. Capital letters count.
- **Check the API key.** Its team needs the three permissions. With portfolio access control on, it needs access to the project too.
- **Check the plugin's permissions.** To use `spec.owner`, it needs [`catalog.entity.read`](#permissions) on groups.

If it shows the latest version and you deployed another, check that the plugin can read [the deployments](#permissions).

### Metrics

| Metric | Labels | Meaning |
|---|---|---|
| `dependencytrack_server_up` | `server` | 1 while the Dependency-Track answers |
| `dependencytrack_projects` | `server` | Projects read, of those that entities use |
| `dependencytrack_last_read_timestamp_seconds` | `server` | When a project was last read |
| `dependencytrack_entities` | `result` | Entities the rules select. `result` is `found`, `missing` (no such project, or not allowed) or `unmatched` (the rule gives no name). |
| `dependencytrack_webhooks_total` | `server`, `result` | Webhooks received. `result` is `accepted`, `ignored` (about no project), `bad_request`, `bad_secret` or `no_secret`. |

It also serves [the SDK's](../sdk/README.md#the-sdks-metrics).

### Audit events

| Type | When |
|---|---|
| `security-source.webhook.refuse` | Webhooks with a wrong secret or none, counted once a minute by address |

## Development

```sh
make build
make test
```

`testdata` has what real servers of both versions answered. To test against one of yours, with a project that has policy violations and vulnerabilities:

```sh
export KIGUMI_TEST_DEPENDENCYTRACK_URL=https://dependencytrack.example.com
export KIGUMI_TEST_DEPENDENCYTRACK_KEY_FILE=/path/to/key
export KIGUMI_TEST_DEPENDENCYTRACK_PROJECT=payments-checkout
export KIGUMI_TEST_DEPENDENCYTRACK_VERSION=1.4.0
go test -run TestRealDependencyTrack -v .
```
