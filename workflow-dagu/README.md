# workflow-dagu

Runs kigumi workflows on [Dagu](https://github.com/dagucloud/dagu). People start them from the [workflows](../workflows/README.md) plugin; this plugin turns a Dagu DAG into a form and starts the run.

## Features

- **Forms from DAG params:** types, titles, descriptions, choices, defaults and limits become form fields.
- **Validation before start:** values are checked before Dagu gets them, and Dagu checks them again.
- **Labels on every run,** from the workflow and from admin config, so [catalog-dagu](../catalog-dagu/README.md) shows each run on the right entity.
- **Permission checked** on every start.

## Quick start

```yaml
plugins:
  - name: workflow-dagu
    run: ./kigumi-plugins/workflow-dagu/bin/workflow-dagu
    config:
      url: http://dagu.internal:8080
      tokenFile: /etc/kigumi/dagu-workflow-token
      labels:
        workflow: "{name}"
```

A `Workflow` with `engine: workflow-dagu` names a DAG in `workflow`. The DAG's params are the form:

```yaml
# restart-service.yaml, in Dagu's DAGs folder
params:
  - name: ENV
    type: string
    title: Environment
    enum: [dev, staging, prod]
    default: dev
    required: true
  - name: REPLICAS
    type: integer
    minimum: 1
    maximum: 9
    default: 2
```

> [!WARNING]
> Dagu keeps params in its run history. Don't ask for secrets in a form.

## Run labels

A run gets the workflow's `spec.labels`, then the labels from config. Config wins on the same key, so admins have the final say. `started-by` is always set to who started it.

```yaml
kind: Workflow
spec:
  labels:
    service: "{values.SERVICE}"
    env: prod
```

Templates use [catalog-dagu's fields](../catalog-dagu/README.md#matching-runs-to-entities), plus `{values.<field>}` for form values. A label whose value is missing is left out.

## Links to runs

After starting, users get a link to the run:

- Started from an entity's Workflows tab: the entity's **Runs** tab, when the run has all of `entityLabels`.
- Otherwise: the run on the Workflow's catalog page, when catalog-dagu shows runs there.
- Otherwise: the run in Dagu.

To show runs on Workflow pages, give catalog-dagu the same labels for the `workflow` kind:

```yaml
# catalog-dagu config
match: {kinds: [component, workflow]}
kindLabels:
  workflow:
    workflow: "{name}"
```

## Permissions

With [permission-rbac](../permission-rbac/README.md) or another permission plugin installed, starting a run needs `workflow.run.start` on the Workflow entity. A Workflow the user can't read can't be started.

## Configuration

| Key | Default | Description |
|---|---|---|
| `url` | required | Dagu's base URL |
| `tokenFile` | none | File with a Dagu API key (`operator` role). Read on every call, so it can be rotated in place |
| `labels` | none | Labels added to every run (1 to 10). Use the ones catalog-dagu uses for the `workflow` kind |
| `entityLabels` | none | The labels catalog-dagu finds an entity's runs by. Needed for links to an entity's Runs tab |
| `externalUrl` | `url` | Dagu's address for users, when it differs from `url` |

Dagu's community edition allows two API keys, so this one may have to be shared with catalog-dagu's `actionsTokenFile`.

## Development

```sh
make build
make test
```

Dagu is GPL-3.0. This plugin only calls its HTTP API.
