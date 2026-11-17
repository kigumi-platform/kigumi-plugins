# catalog-dagu

[Dagu](https://github.com/dagucloud/dagu) workflow runs on catalog entities in [kigumi](https://kigumi.sadman.xyz/kigumi). Teams see their service's builds, deploys and jobs where they already look, without opening Dagu.

## Features

- **Runs card** on the entity's Overview with the latest runs, and a **Runs** tab with full history, both only on entities with runs the user may see, unless the catalog's [`empty`](../catalog/docs/entity-pages.md#empty-tabs-and-cards) says to show them anyway.
- **Run view:** each step as a dependency graph or timeline, live while the run is going, with parameters, outputs and errors.
- **Logs:** colour, line numbers, search with regular expressions, live tail, copy and download.
- **Actions:** stop, cancel, retry, run again and delete, each behind its own permission.
- **No Dagu details in entities:** runs are matched by labels built from fields the entity already has.

## Quick start

```yaml
plugins:
  - name: catalog-dagu
    run: ./kigumi-plugins/catalog-dagu/bin/catalog-dagu
    config:
      url: http://dagu.internal:8080
      tokenFile: /etc/kigumi/dagu-token
      labels:
        service: "{name}"
        env: "{labels.env}"
```

Create the API key in Dagu under API keys. `viewer` is enough to show runs. Add `actionsTokenFile` with an `operator` key (or `developer`, to delete) to turn on actions.

## Matching runs to entities

Runs are found by their Dagu labels. A DAG declares them, or a run gets them when it starts:

```yaml
# a Dagu DAG
labels: [service=receipts, env=prod]
```

The `labels` config turns an entity into the labels its runs carry. With the quick start config, entity `receipts` labelled `env: prod` shows runs labelled `service=receipts` and `env=prod`. Moving to another engine changes config, not entities.

Label values are [templates](../guides/expressions.md#templates) of the entity's fields, such as `"{name}"` or `"ci-{name}"`; `values.<field>` is not one here, since there is no form. Dagu lowercases label values, so the plugin does too, and a value Dagu would not take as a label is an error. A label whose field is missing is left out. An entity with no labels at all shows no runs, never every run.

Give one kind its own labels with `kindLabels`:

```yaml
kindLabels:
  workflow:
    workflow: "{name}"
```

## Permissions

With [permission-rbac](../permission-rbac/README.md) or another permission plugin installed, each action is checked on the entity:

| Permission | Allows |
|---|---|
| `workflow.run.read` | Seeing runs |
| `workflow.log.read` | Reading logs |
| `workflow.run.start` | Retry and Run again |
| `workflow.run.stop` | Stop and Cancel |
| `workflow.run.delete` | Delete |

Actions reach only the runs that belong to that entity, and users see only the actions they may take.

An action on a run is checked again with the run's labels, as Dagu reports them, as `context.labels`, `context.target`, the entity the run is for (the entity acted on; none for a Workflow's own runs), and `context.entities`, every entity it touches, the target among them, so a [policy](../permission-rbac/docs/policies.md#conditions-cel) can tell production runs from others: a change freeze that blocks `workflow.run.start` on production runs also blocks retrying or re-running one.

```yaml
apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: workflow-operator}
spec:
  permissions: ["workflow.*.read", workflow.run.start, workflow.run.stop]
```

## Configuration

| Key | Default | Description |
|---|---|---|
| `url` | required | Dagu's base URL |
| `labels` | required | Labels an entity's runs carry (1 to 10) |
| `kindLabels` | none | Other labels for one kind, in place of `labels` |
| `match` | `{kinds: [component]}` | Entities that get the card and tab: `kinds`, `types`, `annotations` |
| `match.not` | none | Entities to leave out, as a list of matches with those fields, such as `[{types: [library]}]`. Needs a catalog that applies `not`; an older one gets neither the card nor the tab |
| `tokenFile` | none | File with a Dagu API key for reading runs (`viewer`) |
| `actionsTokenFile` | none | File with a Dagu API key for actions (`operator`, or `developer` to delete) |
| `externalUrl` | `url` | Dagu's address for users, when it differs from `url` |
| `refresh` | `15s` | How often an open page checks for new runs. `0s` turns it off |
| `runningRefresh` | `5s` | Same, while a run is going |

Key files are read on every request, so keys can be rotated in place.

## Development

```sh
make build
make test
```

Dagu is GPL-3.0. This plugin only calls its HTTP API.
