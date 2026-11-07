# api-docs

Interactive docs for kigumi's own APIs, at `/api-docs`. Developers find every API they can use in one place and try requests as themselves.

## Features

- **Core, plugin and capability APIs** in one list, rendered with [Scalar](https://scalar.com).
- **Try it out** with your own session, so a request does exactly what you're allowed to do.
- **Zero setup:** a plugin that publishes an OpenAPI document shows up on its own.
- **Per-user:** people see only the plugins they may use.
- Self-contained: nothing loads from other sites. Follows your branding and theme.

## Quick start

```yaml
plugins:
  - name: api-docs
    run: ./kigumi-plugins/api-docs/bin/api-docs
```

No configuration.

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
