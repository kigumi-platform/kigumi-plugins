# workflow-dagu

Starts catalog `Workflow` entities in [Dagu](https://github.com/dagucloud/dagu). It provides `workflow.v1`: the fields of a Workflow are the DAG's params, and a run gets labels built from the entity, so [`catalog-dagu`](../catalog-dagu/README.md) finds it. People use it through the [`workflows`](../workflows/README.md) page. Dagu is GPL-3.0; this plugin only calls its HTTP API.

## Workflows

A [`Workflow`](../catalog/docs/kinds.md#workflow) with `engine: workflow-dagu` names a DAG in `workflow`. The form comes from the DAG's params:

```yaml
params:
  - name: ENV
    type: string
    title: Environment
    description: Where the first deployment goes.
    enum: [dev, staging, prod]
    default: dev
    required: true
  - name: REPLICAS
    type: integer
    minimum: 1
    maximum: 9
    default: 2
```

Values are checked against the params before the run starts, and Dagu checks them again. Params are kept in Dagu's run history, so a form is no place for secrets.

## Runs

A run gets the configured `labels`, built from the Workflow entity, and `started-by` with who started it. The answer links to the run on the entity's catalog page when `catalog-dagu` is installed, the user may use it and its tab matches the entity, and to the run in Dagu otherwise.

## Permissions

With a `permission.v1` provider installed, starting a run needs `workflow.run.start` on the Workflow: resource type `catalog-entity`, ref the entity ref, attributes the entity. The entity is read as the user, so a Workflow they may not read does not exist for them.

## Configuration

```yaml
plugins:
  - name: workflow-dagu
    run: ./kigumi-plugins/workflow-dagu/bin/workflow-dagu
    config:
      url: http://dagu.internal:8080
      tokenFile: /etc/kigumi/dagu-workflow-token
      labels:
        service: "{name}"
```

| Key | Default | Meaning |
|---|---|---|
| `url` | required | Dagu's base URL, for its API. |
| `labels` | required | Dagu label key to template, 1 to 10, as in [`catalog-dagu`](../catalog-dagu/README.md#matching-runs-to-entities). Use the same ones, or `catalog-dagu` will not find the runs. |
| `tokenFile` | none | A file holding a Dagu API key with the `operator` role, read on each call, so it can be rotated in place. Dagu's community edition allows two API keys, so this one may have to be `catalog-dagu`'s `actionsTokenFile`. |
| `externalUrl` | `url` | The address users reach Dagu at, for links to runs, when it is not `url`. |

To show runs on Workflow pages, add `workflow` to `catalog-dagu`'s `match`.

## Build and test

```sh
make build
make test
```
