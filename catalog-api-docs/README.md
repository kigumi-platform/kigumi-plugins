# catalog-api-docs

Adds a **Definition** tab and an **API summary** card on the Overview to catalog `API` entities of type `openapi` in [kigumi](https://kigumi.sadman.xyz/kigumi), rendering the entity's `spec.definition` (an OpenAPI 3 document, YAML or JSON) with [Scalar](https://scalar.com). It is the catalog's counterpart of `api-docs`, which documents kigumi's own APIs.

It provides `catalog-entity-ui.v1`, so the catalog finds it on its own: the tab and card appear on matching entities for users who may read them and use this plugin (`plugin.access`). The plugin serves its modules and Scalar from `/catalog-api-docs/assets/`; the card asks `/api/catalog-api-docs/summary?ref=<entity ref>`, which reads the entity from the catalog as the user and returns its title, version, format, operation count and servers. The card is plain markup and declares `remote`, so by default the page draws it with its own kit; the Definition tab, Scalar's own document, runs in a frame that fills the window below the entity's header. Under `native` both run in the page.

```yaml
apiVersion: kigumi/v1
kind: API
metadata: {name: payments-api}
spec:
  type: openapi
  owner: team-a
  definition: |
    openapi: 3.1.0
    info: {title: Payments API, version: 1.2.0}
    paths: {}
```

Definitions are written by whoever can edit the catalog, so they are not trusted:

- "Test Request" is off, and the catalog page's Content-Security-Policy keeps the page from loading or sending anything to another site (a definition's `servers` and external `$ref`s are not contacted).
- Scripts run only from this site: Markdown in a definition that slips past Scalar's sanitising cannot run code.
- Scalar's web fonts, telemetry and assistant are off and its links to hosted products are hidden. Its colours and fonts come from `kit.css`, so the branding and the light/dark switch apply.

Scalar (`web/scalar/`, MIT) is bundled in the binary, as in `api-docs`; the two plugins do not depend on each other. Its styles are global, so the Definition element renders without a shadow root; the tab is the only extension on its page.

## Configuration

None. Add it to `kigumi.yml`, with `catalog` installed:

```yaml
plugins:
  - name: catalog-api-docs
    run: ./kigumi-plugins/catalog-api-docs/bin/catalog-api-docs
```

## Build and test

```sh
make build    # writes bin/catalog-api-docs
make test     # go vet and go test -race
make scalar SCALAR_VERSION=<version>   # update the bundled Scalar
```
