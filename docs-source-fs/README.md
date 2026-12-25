# docs-source-fs

Serves documentation pages from folders on kigumi's host to the [docs](../docs/README.md) plugin. Good for a mounted volume, a checkout kept up to date by another tool, or local development.

## Features

- **No restart:** pages change as soon as the files do.
- **Only the folders you name:** Documentation entities can't point anywhere else.
- **Choose the files** with patterns, for all folders or for one.
- **Edit links** when a folder is a checkout of a repository.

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
| `roots` | required | The folders docs can be in, by name: a path, or the fields below. Use absolute paths |
| `roots.<name>.path` | required | The folder |
| `roots.<name>.exclude` | none | More files to leave out of this folder |
| `roots.<name>.editUrl` | none | Where a page is edited, for its Edit link. `{path}` is the file in the folder. See the [patterns for each git host](../docs-source-git/README.md#edit-links) |
| `include` | `["**/*.md", "**/*.png", "**/*.jpg", "**/*.jpeg", "**/*.gif", "**/*.svg", "**/*.webp", "**/mkdocs.yml", "**/mkdocs.yaml"]` | Files to serve. The docs plugin reads the navigation from `mkdocs.yml` |
| `exclude` | `["**/.env*", "**/*.pem", "**/*.key"]` | Files never to serve, such as `drafts/**` |

- **Patterns** match the path in the root, and `**` matches any number of folders. `payments/drafts/**` leaves out the drafts of one folder.
- **Leave out large folders** with a pattern that ends in `/**`, such as `**/node_modules/**`. They are then not read at all.
- **Names of roots** have lowercase letters, digits, `.`, `_` and `-`.

These are never served:

- hidden files and folders
- files over 8 MiB
- symlinks that leave the entity's folder. A root itself can be a symlink.

## Development

```sh
make build
make test
```
