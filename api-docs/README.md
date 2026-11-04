# api-docs

Documentation of [kigumi](https://kigumi.sadman.xyz/kigumi)'s own APIs, at `/api-docs`. It shows:

- **core:** the `/_kigumi` endpoints browsers and UI shells use;
- **Catalog API:** the catalog as browsers and scripts call it, at `/api/_cap/catalog.v1` (shown when a catalog is installed);
- **plugins:** every plugin that publishes an OpenAPI document (manifest `api.openapi`) and that the user may use;
- **capabilities:** the specifications of the shared capabilities (`catalog.v1`, `permission.v1`, ...), read-only because they describe the plugin-facing calls.

The list comes from core's `GET /_kigumi/apis`, so a new plugin with an API document shows up without configuring anything here. With `permissions.pluginAccess`, users see only the plugins they may open.

The documents are rendered with [Scalar](https://scalar.com), bundled in the binary (`web/scalar/`, MIT). Nothing is loaded from another site: Scalar's web fonts, telemetry and assistant are off, its links to hosted products are hidden, and the page's Content-Security-Policy allows only this origin. Scalar takes its colours and fonts from `kit.css`, so the `ui-shell` branding and the light/dark switch apply.

"Test Request" calls the API on this host with the signed-in user's session, so a request does exactly what that user may do.

## Configuration

None. Add it to `kigumi.yml`:

```yaml
plugins:
  - name: api-docs
    run: ./kigumi-plugins/api-docs/bin/api-docs
```

## Publishing a plugin's API

Serve an OpenAPI 3 document (YAML or JSON) under the plugin's API prefix and name it in the manifest:

```yaml
api:
  openapi: /openapi.yml     # served at /api<mount>/openapi.yml
```

Write the document's paths relative to `/api<mount>` (`/policies`, not `/api/permissions/policies`) and leave out `servers`: api-docs points "Test Request" at the plugin's real prefix. `permission-rbac` is an example.

## Build and test

```sh
make build    # writes bin/api-docs
make test     # go vet and go test -race
make scalar SCALAR_VERSION=x.y.z   # update the bundled Scalar from npm
```
