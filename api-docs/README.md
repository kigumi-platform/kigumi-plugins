# api-docs

Interactive docs for kigumi's own APIs, at `/api-docs`. People open them from the user menu, under **Help › API reference**. They find every API they can use in one place and try requests as themselves.

For the APIs of your own services, use [catalog-api-docs](../catalog-api-docs/README.md).

## Features

- **Core, plugin and capability APIs** in one list, rendered with [Scalar](https://scalar.com).
- **Try it out** with your own session, so a request does exactly what you're allowed to do.
- **Zero setup:** a plugin that publishes an OpenAPI document shows up on its own.
- **Per-user:** people see only the plugins they can use.
- Self-contained: nothing loads from other sites. Follows your branding and theme.

## Quick start

```yaml
plugins:
  - name: api-docs
    run: ./kigumi-plugins/api-docs/bin/api-docs
```

No configuration. To have it in the sidebar too, give it a label there:

```yaml
  - name: api-docs
    run: ./kigumi-plugins/api-docs/bin/api-docs
    nav: {label: API reference, icon: code, order: 95}
```

## Publish your plugin's API

Serve an OpenAPI 3 document (YAML or JSON) and name it in your plugin's manifest:

```yaml
api:
  openapi: /openapi.yml     # served at /api<mount>/openapi.yml
```

Write paths relative to your API prefix (`/policies`, not `/api/permissions/policies`) and leave out `servers`. [permission-rbac](../permission-rbac/README.md) is an example.

## Development

```sh
make build
make test
make scalar SCALAR_VERSION=x.y.z   # update the bundled Scalar
```
