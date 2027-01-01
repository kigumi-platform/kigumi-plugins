# sonarqube

Shows how good each entity's code is, from [SonarQube](https://www.sonarsource.com/products/sonarqube/): the quality gate, test coverage, duplication and ratings. It works with SonarQube Server, the Community Build and SonarQube Cloud.

What it reads is used in three places:

| Where | What |
|---|---|
| The entity's page | A card and a tab, **SonarQube** |
| [security](../security/README.md) | The security problems and secrets that SonarQube found, next to those of other tools |
| [scorecards](../scorecards/README.md) | [Facts](#facts) for your standards, such as "passes the quality gate" |

It only reads. Your CI analyzes the code, as before.

## Quick start

1. In SonarQube, make a token for a user that can only browse the projects kigumi may show. Put it in a file, such as `secrets/sonarqube-token`.
2. Look at how your projects' keys are made. Here, they are the team and the service: `payments-checkout`.
3. Add the plugin, with a rule that makes the key from the entity:

   ```yaml
   plugins:
     - name: sonarqube
       run: ./kigumi-plugins/sonarqube/bin/sonarqube
       config:
         secretsDir: ./secrets
         servers:
           - id: main
             url: https://sonarqube.example.com
             read: {source: token, token: {file: sonarqube-token}}
         projects:
           - match: {kinds: [component]}
             project: "{spec.owner|name}-{name}"
             limits: ["{spec.owner|name}-*"]
   ```

4. Grant [the permissions](#permissions).

Now the component `checkout`, owned by `group:default/payments`, shows the project `payments-checkout`.

### SonarQube Cloud

Give the organization's key too:

```yaml
servers:
  - id: cloud
    url: https://sonarcloud.io
    organization: acme
    read: {source: token, token: {file: sonarqube-token}}
```

Only projects of that organization are shown.

## Whose project it is

`projects` is a list of rules. The first one whose `match` selects the entity is used. `project`, `limits` and `server` are [templates](../guides/expressions.md) of the entity's fields.

An entity without a project has no card and no tab.

### An entity with another project

Give the key on the entity:

```yaml
metadata:
  annotations:
    kigumi/project.sonarqube: payments-old-checkout
```

- If you run the plugin under another name, the annotation ends in that name.
- The entity's page shows whether the project was found.

### Limits

Teams choose their entities' names and annotations. Without a limit, a team could name another team's project and see its problems.

So every rule has `limits`: the keys a project can have, where `*` stands for any characters. Use a field the team can't choose freely, such as its owner. `["*"]` allows every project, which fits when everyone may see all of them.

A project outside the limits is never asked for. People see the same message as for a project that isn't there.

## What it shows

Everything is about the main branch, as of its last analysis. New code is what SonarQube counts as new, such as since the last version.

- **The quality gate,** with the conditions that failed and what they need.
- **Coverage and duplication,** of new code and of all code.
- **Reliability and maintainability,** from A to E, with the number of problems.
- **Security,** the same way. The problems themselves are in the [security](../security/README.md) plugin.

### Security problems

The security plugin gets each open issue that affects security, with its file and line.

| In SonarQube | In kigumi |
|---|---|
| Blocker | Critical |
| High | High |
| Medium | Medium |
| Low, Info | Low |
| Accepted | Accepted, with the last comment as the reason |
| False positive | Not a problem, with the last comment as the reason |

- **Secrets in code** show only the rule and the place, never what was found.
- **Security hotspots** aren't read. Recent versions of SonarQube have issues in their place.
- **More than 10,000 issues** in one project can't be listed by SonarQube. The security plugin then tells that some are missing.

### Facts

For [scorecards](../scorecards/README.md):

| Fact | Type | Meaning |
|---|---|---|
| `quality.gatePassed` | boolean | Whether the code passes the quality gate |
| `quality.coverage` | number | Test coverage in percent |
| `quality.newCoverage` | number | Test coverage of new code in percent |
| `quality.duplication` | number | Duplicated lines in percent |
| `quality.reliabilityRating` | string | `A` to `E` |
| `quality.maintainabilityRating` | string | `A` to `E` |
| `quality.analyzedAt` | time | When the code was last analyzed |

Facts are empty for a project that was never analyzed.

A scorecard with your standard for code can look like this:

```yaml
apiVersion: scorecard.kigumi/v1
kind: Scorecard
metadata: {name: code-quality, namespace: kigumi-system, title: Code quality}
spec:
  owner: admins
  match: {kinds: [component], types: [service]}
  method: score
  scale: {preset: letters}
  checks:
    - id: quality-gate
      title: Passes the quality gate
      weight: 2
      expression: facts.quality.gatePassed == true
      message: Fix what its SonarQube tab lists as failed.
    - id: tested
      title: Tests run 70% of the code
      weight: 1
      expression: facts.quality.coverage != null && facts.quality.coverage >= 70.0
      message: Add tests for the code that none runs.
```

## How fresh it is

Each project is read every 15 minutes. With a webhook, kigumi reads it as soon as an analysis is done:

1. Make a long random secret and put it in a file in `secretsDir`, such as `sonarqube-webhook`.
2. Name the file in the config: `webhookSecret: sonarqube-webhook`.
3. In SonarQube, add a webhook with that secret and this address, where `main` is the server's `id`:

   ```
   https://kigumi.example.com/api/_cap/security-source.v1@sonarqube/tools/main/hooks
   ```

To change the secret, put the new one on the file's first line and keep the old one on the second. Change it in SonarQube, then remove the second line.

If SonarQube is away, the last numbers stay for a day.

## Permissions

| Who | Needs | On |
|---|---|---|
| People | `sonarqube.project.read` | The entities whose code quality they see |
| This plugin | `catalog.entity.read` | The entities its rules select, and those that the templates name, such as the group in `spec.owner` |
| The security plugin | `security-source.finding.read` | The entities its rules select |

With [permission-rbac](../permission-rbac/README.md):

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: code-quality}
spec:
  rules:
    - effect: allow
      plugins: [sonarqube]
      permissions: [catalog.entity.read]
      resources: {types: [catalog-entity], kinds: [component, group]}
    - effect: allow
      plugins: [security]
      permissions: [security-source.finding.read]
      resources: {types: [catalog-entity], kinds: [component]}
    - effect: allow
      subjects: ["group:default/developers"]
      permissions: [sonarqube.project.read]
      resources: {types: [catalog-entity]}
```

## Configuration

| Key | Default | Description |
|---|---|---|
| `secretsDir` | required | The directory with the tokens and webhook secrets, one file each, such as a mounted Kubernetes Secret. Files are read on every use. |
| `servers` | required | The SonarQubes to read, up to 20 |
| `servers[].id` | required | The server's id: lowercase letters, digits and `-`. It is in the webhook's address. |
| `servers[].title` | `SonarQube` | What people see. With several servers, the default has the id too. |
| `servers[].url` | required | The address kigumi reads from. Use `https`: with `http`, the token travels readable. |
| `servers[].publicUrl` | `url` | The address people open, when it is another one |
| `servers[].organization` | none | The organization's key. Required for SonarQube Cloud. |
| `servers[].caFile` | the system's | A PEM file with your private CA |
| `servers[].webhookSecret` | none | The file in `secretsDir` with [the webhook's secret](#how-fresh-it-is). Without it, no webhook is taken. |
| `servers[].read.source` | required | `token` |
| `servers[].read.token.file` | required | The file in `secretsDir` with the token |
| `projects` | required | [Whose project it is](#whose-project-it-is), up to 50 rules |
| `projects[].match` | required | The entities the rule is for, an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors) |
| `projects[].project` | required | The project's key |
| `projects[].server` | the only one | The id of the server with the project. Required with several servers. |
| `projects[].limits` | required | [The keys allowed](#limits), one or more patterns |
| `quality.enabled` | `true` | Whether to show the card and tab and give the facts |
| `findings.enabled` | `true` | Whether to give security problems to the security plugin |

## Is it working?

The Status page shows these conditions:

| Condition | If it is false |
|---|---|
| `SonarQubeReachable` | A server is away, or refuses the token. The message has the reason. |
| `TokenValid` | A token has expired, or will within 14 days. Make a new one and replace the file. |
| `Watching` | Changes to entities can't be heard, such as while core restarts. |

If an entity shows nothing:

- **Compare the key** that its rule makes with the one on the project's page in SonarQube.
- **Check the token.** Its user needs the permission Browse on the project.
- **Check the plugin's permissions.** To use `spec.owner`, it needs [`catalog.entity.read`](#permissions) on groups.

### Metrics

| Metric | Labels | Meaning |
|---|---|---|
| `sonarqube_server_up` | `server` | 1 while the SonarQube answers |
| `sonarqube_projects` | `server` | Projects read, of those that entities use |
| `sonarqube_last_read_timestamp_seconds` | `server` | When a project was last read |
| `sonarqube_token_expiry_timestamp_seconds` | `server` | When the token expires, if SonarQube tells |
| `sonarqube_entities` | `result` | Entities the rules select. `result` is `found`, `missing` (no such project, or not allowed) or `unmatched` (the rule gives no key). |
| `sonarqube_webhooks_total` | `server`, `result` | Webhooks received. `result` is `accepted`, `ignored` (another branch), `bad_request`, `bad_secret` or `no_secret`. |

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

`testdata` has what a real SonarQube answered. To test against one of yours, with a project that has security issues:

```sh
export KIGUMI_TEST_SONARQUBE_URL=https://sonarqube.example.com
export KIGUMI_TEST_SONARQUBE_TOKEN_FILE=/path/to/token
export KIGUMI_TEST_SONARQUBE_PROJECT=payments-checkout
go test -run TestRealSonarQube -v .
```

For SonarQube Cloud, set `KIGUMI_TEST_SONARQUBE_ORGANIZATION` too.
