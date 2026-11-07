# catalog-api-docs

Interactive OpenAPI docs on catalog `API` pages in [kigumi](https://kigumi.sadman.xyz/kigumi). Every API in your catalog gets a readable reference, next to its owner, consumers and dependencies.

## Features

- **Definition tab:** the full OpenAPI document, rendered with [Scalar](https://scalar.com).
- **API summary card** on the Overview: title, version, number of operations and servers.
- **Safe for untrusted definitions:** sending requests is off, and the page contacts no other site.
- Follows your branding and light/dark theme.

## Quick start

Install it next to the [catalog](../catalog/README.md):

```yaml
plugins:
  - name: catalog-api-docs
    run: ./kigumi-plugins/catalog-api-docs/bin/catalog-api-docs
```

Any `API` entity of type `openapi` with a `definition` gets the tab and card:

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

No configuration.

## Security

Anyone who can edit the catalog can write a definition, so definitions are treated as untrusted. "Test Request" is off, servers and external `$ref`s in a definition are never contacted, and scripts run only from kigumi itself. Scalar is bundled, with its telemetry, web fonts and assistant features off.

## Development

```sh
make build
make test
make scalar SCALAR_VERSION=<version>   # update the bundled Scalar
```
