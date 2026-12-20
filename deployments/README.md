# deployments

A **Deployments** tab on catalog pages in [kigumi](https://kigumi.sadman.xyz/kigumi): what is live where, and what went before, from the deploy tools you already run. kigumi keeps none of it; each tool that provides [`deployment-source.v1`](https://kigumi.sadman.xyz/kigumi/spec/capabilities/deployment-source.v1/openapi.yml) is asked as the person looking.

## Features

- **On an instance** (a component or resource in one environment): for each deploy tool, what is live now, its health when the tool watches it, such as Argo CD's, and its deployments, newest first, each with its version, status, who and when, linked to its run on the Runs tab and to the tool. They come page by page, each tool its own pager.
- **On a component or resource with instances:** a grid of where it runs, one row per instance by its Environment's tier, production first, with the version live there, its health and the latest deployment, so prod behind staging, or a failing environment, shows at a glance. Each row opens the instance's own tab.
- **As a whole:** a tool may deploy a component itself too, such as an Argo CD app of apps over its instances' apps; what it says of the component shows below the grid. Each tool ties the component and each instance to its own apps in its configuration, such as an annotation on each; kigumi infers nothing from the tool, as the catalog's `instanceOf` already says what belongs to what.
- **On one in a single environment** (its own `environment`, no instances): its own deployments, as on an instance.
- **Many tools:** each one's answer is its own section, so you always see where a version comes from. A tool that is down says so; the others still show. One that could read only part, such as one of several workflow engines, says what is missing.
- **Live:** a tool that says what it knows of an entity changed (deployment-source.v1's `deployment-source.deployment.changed.v1`, to who is likely watching, such as the entity's owners and whoever started the deploy) has the tab ask again within a second, a new deployment showing without a reload; it also asks every 5 minutes while events arrive and every minute while they do not, for whoever an event was not to. Once older deployments are paged in, it leaves what is shown alone.
- **A badge on the tab** ([badge.v1](../../kigumi/docs/plugin-development.md#badges), `deployments/status`): `deploying` (blue) while a deployment of the entity or one of its instances is going, else `failed` (red) when a tool's latest failed, else `degraded` (amber) when what is live is, else nothing; from the tools the person may see. The catalog's layout may move it or leave it out (`badge: none`).
- **Hidden when empty:** the tab shows only where a tool says something of the entity or of one of its instances, unless the catalog's `entityPage.empty` says to show it.
- **Who sees what:** the entity, each instance and each Environment are read as the person looking, so they see only rows they may read, and each tool answers only for entities they may read and whose deployments they may see (`deployment-source.history.read`). A tool that says they may not shows that alone in the tab and is left out of the grid; when every tool says so, there is no tab. A run's logs still need the workflow permissions.

## Quick start

Install it next to the [catalog](../catalog/README.md) and a deploy tool, such as [deployment-source-workflows](../deployment-source-workflows/README.md) for deploys run as workflows:

```yaml
plugins:
  - name: deployments
    run: ./kigumi-plugins/deployments/bin/deployments
```

## Configuration

| Key | Default | Description |
|---|---|---|
| `entityTab.match` | `{kinds: [instance, component, resource]}` | Entities that get the Deployments tab: an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"), including `not`, a list of matches of entities to leave out, such as `[{types: [library]}]` (needs a catalog that applies `not`; an older one gets no tab). A `filter` (CEL) is refused: this plugin also decides for itself which entities have the tab, without the user's view of an entity that a filter reads. What only the catalog knows of an entity, `within`, `tiers` and `problems`, it is asked, as the plugin, so the tab and what this plugin answers on it agree whoever looks; while it cannot answer, such a match gives no tab |

## Writing a deploy tool plugin

Provide `deployment-source.v1` and answer `GET /_kigumi/cap/deployment-source.v1/deployments?entity=&limit=&cursor=` (kigumi's docs/plugin-development.md). Tie an entity to what your tool deploys in your own configuration, such as an annotation `kigumi/argocd-app` or a template of its name, and answer no `current` and no items for one you know nothing of.

## Development

```sh
make build
make test
```
