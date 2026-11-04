# catalog-source-fs

Catalog source for [kigumi](https://kigumi.sadman.xyz/kigumi): it reads Backstage-style YAML files from a directory and hands their documents to the [`catalog`](../catalog/README.md) plugin through the `catalog-source.v1` capability. It has no mount, UI, API of its own or permissions; the catalog validates the documents, merges them with other sources (such as `catalog-source-git`), computes relations and serves them.

Keep the files in git next to your code or in one catalog repository, and point `root` at the checkout (or let `catalog-source-git` keep the checkout for you).

## Configuration

Set in `kigumi.yml` under the plugin's `config`.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `root` | string, required | | Directory to read. A relative path resolves against the plugin's working directory, so use an absolute path. |
| `include` | array of globs | `["**/*.yaml", "**/*.yml"]` | Patterns relative to `root`. `**` matches any number of directories, including none. Other segments use `*`, `?` and `[...]`. |
| `exclude` | array of globs | `[]` | Patterns, as for `include`, of files to skip even when included (for example `drafts/**`). |

Hidden directories (names starting with `.`) are skipped.

```yaml
apiVersion: kigumi/v1

plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
  - name: catalog-source-fs
    run: ./kigumi-plugins/catalog-source-fs/bin/catalog-source-fs
    config:
      root: /srv/catalog
      include: ["**/catalog-info.yaml", "people/*.yaml"]
      exclude: ["archive/**"]
```

The plugin declares `runtime.localFs`, so it must run as a managed child (or on a host that shares the catalog directory). It is healthy once configured; a missing or unreadable `root` is reported through `documents`, so the catalog shows it as a problem.

## `documents` (`catalog-source.v1`)

`GET /_kigumi/cap/catalog-source.v1/documents`, called by the catalog through core:

```json
{"items": [{"location": "teams/org.yaml", "line": 12, "document": {"apiVersion": "kigumi/v1", "kind": "Group", "metadata": {"name": "dev"}}}],
 "problems": [{"location": "broken.yaml", "line": 3, "message": "invalid YAML: line 3: did not find expected key"}]}
```

- `items` holds every non-empty YAML document of the matched files, by path and then position in the file. `location` is the path relative to `root` with `/` separators, `line` the 1-based line where the document starts, and `document` the document as JSON (maps with non-string keys get string keys). Nothing is validated here: a document that is not an entity is still returned, and the catalog reports it.
- `problems` lists what could not be read: unreadable files and directories, invalid YAML (the rest of that file is skipped; documents before the error are kept) and values JSON cannot hold.
- Every `200` carries a strong `ETag`, a hash of the body. With `If-None-Match` set to it and nothing changed, the answer is `304`.
- The directory is scanned on every call (path, size and modification time of the matched files) and the files are read again only when that scan changed, so a quiet catalog costs a directory walk per poll. An edit that keeps a file's size and modification time is not noticed until something else changes.
- Before configuration, and while `root` has never been readable, the answer is `503 source_unavailable` (`root not found: <root>`). If `root` becomes unreadable after a successful read, the last documents are kept and the failure is a problem with an empty `location`.

## Example

`examples/catalog/` is a small catalog: groups `admins` and `dev`, users
`alice` and `bob`, system `billing` with components `payments` (with a
`metadata.access` grant) and `ledger` (`tier: restricted`), and in
`kigumi-system/` the Role, RoleBinding and Policy entities that the
permission-rbac catalog source reads. Serve it with the catalog's
`extraKinds: [Role, RoleBinding, Policy]`; without those kinds the policy files
show up as problems. Tests here keep it readable, and the catalog's tests keep
it loading cleanly. `../examples/demo` runs it with auth-basic,
permission-rbac and catalog-source-git.

## Build and test

```sh
make build   # bin/catalog-source-fs
make test    # go vet and go test
```

Dependencies: Go standard library and `gopkg.in/yaml.v3`.
