# deployments

A **Deployments** tab on catalog pages in [kigumi](https://kigumi.sadman.xyz/kigumi): what is live where, and what was live before. It comes from the deploy tools you already run. kigumi keeps none of it.

## Quick start

Install it next to the [catalog](../catalog/README.md) and a plugin for your deploy tool:

| Your deploys | Plugin |
|---|---|
| Argo CD | [deployment-source-argocd](../deployment-source-argocd/README.md) |
| Runs of a workflow engine | [deployment-source-workflows](../deployment-source-workflows/README.md) |

You can install both.

```yaml
plugins:
  - name: deployments
    run: ./kigumi-plugins/deployments/bin/deployments
```

## What people see

**On an instance,** a component or resource in one environment:

- what is live now, and its health if the tool watches it, as Argo CD does
- whether it matches what is declared, such as in git, if the tool compares them. Otherwise it is marked `out of sync`.
- the deployments, newest first, each with its version, status, who and when
- links to the run on the Runs tab, and to the tool

**On a component with instances,** a grid of where it runs. Production comes first. Each row has the version live there, its health and the latest deployment, and opens the instance. You see at a glance that production is behind, or that an environment fails.

A tool can also deploy the component itself, such as an Argo CD app of apps. That shows below the grid.

**On a component in a single environment** (its own `environment`, no instances), its own deployments, as on an instance.

Each deploy tool has its own section, so you see where a version comes from:

- A tool that is down is named, and the others still show.
- A tool that could read only part of its data shows what is missing.

The tab hides when no tool has anything for the entity or its instances. The catalog's [`entityPage.empty`](../catalog/docs/entity-pages.md#empty-tabs-and-cards) can show it anyway.

### Updates

A new deployment shows within a second, without a reload. The tab also asks again every 5 minutes, or every minute while events don't arrive. Once you page to older deployments, it stops changing what you see.

### The badge

The tab has a [badge](../../kigumi/docs/plugins/badges.md) (`deployments/status`), for the first of these that applies to the entity or one of its instances:

| Badge | When |
|---|---|
| `deploying`, blue | A deployment is going |
| `failed`, red | A tool's latest deployment failed |
| `degraded`, amber | What is live is degraded |

It counts only what the person may see. The catalog's layout can move it, or leave it out with `badge: none`.

## Who sees what

- **Entities:** people see only the instances and environments they may read.
- **Deployments:** each tool asks for `deployment-source.history.read` on the entity. If someone lacks it, the tool's section shows that, and the grid leaves the tool out. When every tool refuses, there is no tab.
- **Logs of a run** still need the workflow permissions.

## In a scorecard

A [scorecard](../scorecards/README.md) can ask how the deployments of an instance, a component or a resource go. The facts cover the entity and all its instances, from every deploy tool:

| Fact | Value |
|---|---|
| `facts.deployments.lastSucceededAt` | When it was last deployed with success, in any environment |
| `facts.deployments.lastProductionAt` | The same, in an environment of the tier `production` |
| `facts.deployments.failing` | In how many places the latest deployment that ended has failed |
| `facts.deployments.healthy` | Whether everything live is healthy. Known only for tools that watch health |
| `facts.deployments.inSync` | Whether everything live is what is declared, such as in git. Known only for tools that compare them |

This check passes when production was deployed in the last 90 days:

```yaml
expression: now - facts.deployments.lastProductionAt < duration("2160h")
```

While a deploy tool doesn't answer, no value changes, since the missing answer may be the latest.

The plugin reads these as itself, so grant it what it reads:

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: deployments-reads-deployments}
spec:
  rules:
    - effect: allow
      plugins: [deployments]
      permissions: [catalog.entity.read, deployment-source.history.read]
      resources: {types: [catalog-entity], kinds: [component, instance, resource, environment]}
```

Without the grant, the facts are unknown. With it, everyone who can read an entity sees its facts in scorecards, even if they can't see its deployments. Leave out what they shouldn't learn about.

## Configuration

| Key | Default | Description |
|---|---|---|
| `entityTab.match` | `{kinds: [instance, component, resource]}` | The entities with the tab, an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors) |

To leave libraries out:

```yaml
config:
  entityTab:
    match:
      kinds: [instance, component, resource]
      not: [{types: [library]}]
```

- **`not`** needs a catalog that applies it. With an older one there is no tab.
- **`within`, `tiers` and `problems`** are asked of the catalog, as the plugin and not as the user. While it can't answer, there is no tab.
- **`filter`** is refused, as the plugin has no user's view of the entity to try it on.

## Write a plugin for your deploy tool

Provide [`deployment-source.v1`](../../kigumi/spec/capabilities/deployment-source.v1/openapi.yml). See [Providing a capability](../../kigumi/docs/plugins/providing.md).

- **Tie entities to your tool in your own config,** with a template of the name and the annotation `kigumi/app.<plugin>` for exceptions. Do it for the component and for each instance. kigumi guesses nothing: the catalog's `instanceOf` tells what belongs to what.
- **For an entity you have nothing for,** answer no `current` and no items.
- **Publish `deployment-source.deployment.changed.v1`** when an entity's deployments change, to the people likely to be looking. Open tabs then update at once.

## Development

```sh
make build
make test
```
