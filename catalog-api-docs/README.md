# catalog-api-docs

Interactive OpenAPI docs on catalog `API` pages in [kigumi](https://kigumi.sadman.xyz/kigumi). Every API in your catalog gets a readable reference, next to its owner, consumers and dependencies.

## Features

- **Definition tab:** the full OpenAPI document, rendered with [Scalar](https://scalar.com).
- **API summary card** on the Overview: title, version, number of operations and servers.
- **[APIs tab](#the-apis-tab)** on components, systems or whatever you choose, with the APIs they provide, consume or hold.
- **Hidden when empty:** an API without a definition has no Definition tab or card, and an entity without APIs no APIs tab. The catalog's [`entityPage.empty`](../catalog/docs/entity-pages.md#empty-tabs-and-cards) can show them.
- **Safe for untrusted definitions:** sending requests is off, and the page contacts no other site.
- Follows your branding and light/dark theme.

## Quick start

Install it next to the [catalog](../catalog/README.md):

```yaml
plugins:
  - name: catalog-api-docs
    run: ./kigumi-plugins/catalog-api-docs/bin/catalog-api-docs
```

Any `API` entity of type `openapi` with a `definition` gets the Definition tab and card:

```yaml
apiVersion: kigumi/v1
kind: API
metadata:
  name: payments-api
spec:
  type: openapi
  owner: team-a
  definition: |
    openapi: 3.1.0
    info: {title: Payments API, version: 1.2.0}
    paths: {}
```

The Definition tab and summary card need no configuration.

## The APIs tab

Show an entity's APIs on its own page. Choose which entities get the tab:

```yaml
config:
  entityTab:
    match: {kinds: [component, system]}
```

It lists the APIs the entity provides and consumes. For a system, it lists the APIs in it. People see only those they can read. With several, there is a switcher. OpenAPI is rendered with Scalar, and other kinds, such as gRPC, GraphQL and AsyncAPI, show as text.

`match` is an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors):

- **Leave entities out** with `not`, such as `not: [{types: [library]}]`. An older catalog that doesn't apply `not` shows no APIs tab.
- **`within`, `tiers` and `problems`** are asked of the catalog, as the plugin and not as the person. The tab is then the same for everyone. While the catalog can't answer, there is no tab.
- **`filter`** is refused. It reads the entity as one person sees it, which this plugin can't.

## Configuration

| Key | Default | Description |
|---|---|---|
| `entityTab.match` | no tab | Which entities get [the APIs tab](#the-apis-tab) |

## Security

Anyone who can edit the catalog can write a definition, so definitions are treated as untrusted. So:

- "Test Request" is off.
- Servers and external `$ref`s in a definition are never contacted.
- Scripts run only from kigumi itself.
- Scalar is bundled, with its telemetry, web fonts and assistant features off.

## Development

```sh
make build
make test
make scalar SCALAR_VERSION=<version>   # update the bundled Scalar
```
