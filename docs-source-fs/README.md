# docs-source-fs

Serves documentation pages from folders on kigumi's host to the [docs](../docs/README.md) plugin. Good for a mounted volume, a checkout kept up to date by another tool, or local development.

## Features

- Pages change as soon as the files do, no restart.
- Documentation entities can only point into folders the admin names.
- Choose files with include and exclude patterns, for all folders or one.
- Edit links: when a folder is a checkout of a repository, each page links to where it is edited.

## Quick start

```yaml
plugins:
  - name: docs-source-fs
    run: ./kigumi-plugins/docs-source-fs/bin/docs-source-fs
    config:
      roots:
        handbook: /srv/handbook
        runbooks:
          path: /srv/runbooks
          exclude: ["drafts/**"]
          editUrl: https://github.com/acme/runbooks/edit/main/{path}
```

A Documentation entity then names its folder as `fs:<root>/<folder>`:

```yaml
apiVersion: kigumi/v1
kind: Documentation
metadata:
  name: payments-handbook
spec:
  type: handbook
  owner: team-payments
  source: fs:handbook/payments
```

The folders must be on kigumi's host, so this plugin runs under kigumi, not as a separate service.

## Configuration

| Key | Default | Description |
|---|---|---|
| `roots` | required | Folders Documentation entities may point into, by name. Each is a path, or `path`, `exclude`, which adds to the global `exclude` for that folder, and `editUrl`. Use absolute paths |
| `roots.<name>.editUrl` | none | When the folder is a checkout of a repository, where its files are edited, such as `https://github.com/acme/runbooks/edit/main/{path}`: the docs plugin then shows an Edit link on each page. `{path}` is the file relative to the folder. Patterns for other git hosts are in [catalog-source-git](../catalog-source-git/README.md#edit-links) |
| `include` | `["**/*.md", "**/*.png", "**/*.jpg", "**/*.jpeg", "**/*.gif", "**/*.svg", "**/*.webp", "**/mkdocs.yml", "**/mkdocs.yaml"]` | Files to serve, relative to the root. `**` matches any number of folders. The docs plugin reads navigation from `mkdocs.yml` |
| `exclude` | `["**/.env*", "**/*.pem", "**/*.key"]` | Files never to serve, relative to the root, such as `drafts/**`. A folder a pattern ending in `/**` covers is not even read, so exclude large ones that way, such as `**/node_modules/**`: each tree walks every folder it is not told to skip |

Root names use lowercase letters, digits, `.`, `_` and `-`. Patterns match the path within the root, so `payments/drafts/**` leaves out one folder's drafts. Hidden files and folders are never served, and neither are files over 8 MiB or symlinks that leave the entity's folder. A root itself may be a symlink.

## Development

```sh
make build
make test
```
