# catalog-source-fs

Loads catalog files from a directory into the kigumi [catalog](../catalog/README.md). Good for a mounted volume, a checkout kept up to date by another tool, or local development.

For a git repository, [catalog-source-git](../catalog-source-git/README.md) keeps the checkout for you.

## Features

- Picks up changes on its own, no restart.
- Choose files with include and exclude patterns.
- Invalid YAML and unreadable files show on the catalog's Problems page.
- Backstage `catalog-info.yaml` files work as they are.

## Quick start

```yaml
plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
  - name: catalog-source-fs
    run: ./kigumi-plugins/catalog-source-fs/bin/catalog-source-fs
    config:
      path: /srv/catalog
      include: ["**/catalog-info.yaml", "people/*.yaml"]
      exclude: ["archive/**"]
```

The directory must be on kigumi's host, so this plugin runs under kigumi, not as a separate service.

## Configuration

| Key | Default | Description |
|---|---|---|
| `path` | required | Directory to read. Use an absolute path |
| `include` | `["**/*.yaml", "**/*.yml"]` | Files to read, relative to `path`. `**` matches any number of directories |
| `exclude` | `[]` | Files to skip, relative to `path`, such as `drafts/**` |
| `editUrl` | none | When `path` is a checkout of a repository, where its files are edited, such as `https://github.com/acme/catalog/edit/main/catalog/{path}`: the catalog then shows an Edit link on each entity. `{path}` is the file relative to `path` and `{line}` the line the entity starts on. Patterns for other git hosts are in [catalog-source-git](../catalog-source-git/README.md#edit-links) |

Hidden directories are skipped, and so are symlinks to files outside `path`, which are listed as problems. `path` itself may be a symlink.

## Example catalog

[`examples/catalog/`](examples/catalog) has teams, people, a system with two components, and sample access policies in `kigumi-system/`. The [demo](../examples/demo) serves it.

## Development

```sh
make build
make test
```
