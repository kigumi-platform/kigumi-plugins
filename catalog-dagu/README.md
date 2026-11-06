# catalog-dagu

Shows the [Dagu](https://github.com/dagucloud/dagu) workflow runs of catalog entities in [kigumi](https://kigumi.sadman.xyz/kigumi): a **Workflow runs** card on the Overview with the latest runs, and a **Workflows** tab with every run, newest first, page by page. Each run links to Dagu's own page for it. Both ask again on their own while the page is open, more often while a run is going, and keep the times shown current.

It provides `catalog-entity-ui.v1`, so the catalog finds it on its own: the card and tab appear on matching entities for users who may read them and use this plugin (`plugin.access`). Both are plain markup and declare `kit`, so the page draws them with its own kit.

## Matching runs to entities

Runs are found by Dagu labels, which a DAG declares (`labels: [service=receipts, env=prod]`) or a run is given when it starts. The plugin builds the labels an entity's runs carry from the entity's own fields, with templates in its config, and lists the runs that have all of them:

```yaml
labels:
  service: "{name}"
  env: "{labels.env}"
```

An entity `receipts` with the label `env: prod` gets the runs labelled `service=receipts` and `env=prod`. Entities need nothing written for Dagu, so moving to another engine changes config, not entities.

A template is text with fields in braces: `"{name}"`, `"{namespace}/{name}"`, `"ci-{name}"`. The fields:

| Field | Value |
|---|---|
| `name`, `namespace` | `metadata.name`, `metadata.namespace` |
| `kind` | the kind, lowercase |
| `spec.<field>` | a string field of `spec` |
| `labels.<key>`, `annotations.<key>` | a label or annotation of the entity |

A label whose template names a field the entity does not have is left out; an entity with none of its labels gets no runs, never every run. Dagu lowercases label values and takes only letters, digits, `_`, `.`, `/` and `-`, so a value with anything else (a comma, `*`) is refused rather than sent, as it would change Dagu's filter.

The entity is read from the catalog as the signed-in user, so only users who may read it see its runs, and the labels asked for come from the entity alone.

## Permissions

With a `permission.v1` provider installed (permission-rbac), a user sees an
entity's runs only when allowed `workflow.run.read` on it: resource type
`catalog-entity`, ref the entity ref, attributes the entity. Reading the
entity itself still needs `catalog.entity.read`. Without a provider, everyone
who may read the entity sees its runs.

```yaml
apiVersion: kigumi/v1
kind: RoleBinding
metadata: {name: dev-workflow-viewers}
spec:
  role: workflow-viewer          # a Role with permissions: ["workflow.*.read"]
  subjects: [group:default/dev]
```

## Configuration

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

| Key | Default | Meaning |
|---|---|---|
| `url` | required | Dagu's base URL, for its API. |
| `labels` | required | Dagu label key to template, 1 to 10. Keys are Dagu label keys: lowercase letters, digits, `_`, `.`, `-`. |
| `tokenFile` | none | A file holding a Dagu API key, read on each request, so it can be rotated in place. A key with the `viewer` role is enough: it lists runs but cannot start them. |
| `externalUrl` | `url` | The address users reach Dagu at, for links to runs, when it is not `url` (an internal address, say). |
| `refresh` | `15s` | How often the card and tab ask again for runs while the page is open, as a duration from `1s` to `1h` (`30s`, `5m`); `0s` never. |
| `runningRefresh` | `5s` | The same while a run they show is running, queued or waiting, so it is followed closely; `0s` uses `refresh`. |
| `match` | `{kinds: [component]}` | The entities that get the card and tab: `kinds`, `types` and `annotations`, as in a `catalog-entity-ui.v1` extension. |

Create the key in Dagu under API keys, or with its API: `POST /api/v1/api-keys` with `{"name": "kigumi", "role": "viewer", "allowedSurfaces": ["rest_api"], "attributionClass": "service_account"}`.

The demo (`examples/demo`) downloads and starts Dagu with a few DAGs labelled for `receipts` and `receipts-dev`, and creates the key. Dagu is GPL-3.0; this plugin only calls its HTTP API.

## Build and test

```sh
make build    # writes bin/catalog-dagu
make test     # go vet and go test -race
```
