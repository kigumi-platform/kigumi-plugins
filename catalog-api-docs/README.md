# catalog-api-docs

Interactive OpenAPI docs on catalog `API` pages in [kigumi](https://kigumi.sadman.xyz/kigumi). Every API in your catalog gets a readable reference, next to its owner, consumers and dependencies.

## Features

- **Definition tab:** the full OpenAPI document, rendered with [Scalar](https://scalar.com).
- **API summary card** on the Overview: title, version, number of operations and servers.
- **APIs tab** on components, systems or whatever you choose: the definitions of the APIs an entity provides, consumes or holds, with a switcher when there are several. OpenAPI is rendered with Scalar, other kinds (gRPC, GraphQL, AsyncAPI) shown as text.
- **Hidden when empty:** an API without a definition gets no Definition tab or card, and an entity without APIs no APIs tab, unless the catalog's `entityPage.empty` says to show them.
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

## Configuration

| Key | Default | Description |
|---|---|---|
| `entityTab.match` | no tab | Entities that get the APIs tab, such as `{kinds: [component, system]}`: an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"), including `not`, a list of matches of entities to leave out, such as `[{types: [library]}]` (needs a catalog that applies `not`; an older one gets no APIs tab). A `filter` (CEL) is refused: this plugin also decides for itself which entities have the tab, without the user's view of an entity that a filter reads. What only the catalog knows of an entity, `within`, `tiers` and `problems`, it is asked, as the plugin, so the tab and what this plugin answers on it agree whoever looks; while it cannot answer, such a match gives no tab. It lists the APIs the entity provides and consumes and, for a system, the APIs in it, of those the user may read |

The Definition tab and summary card need no configuration.

## Security

Anyone who can edit the catalog can write a definition, so definitions are treated as untrusted. "Test Request" is off, servers and external `$ref`s in a definition are never contacted, and scripts run only from kigumi itself. Scalar is bundled, with its telemetry, web fonts and assistant features off.

## Development

```sh
make build
make test
make scalar SCALAR_VERSION=<version>   # update the bundled Scalar
```
