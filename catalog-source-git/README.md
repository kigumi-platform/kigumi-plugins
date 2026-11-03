# catalog-source-git

Catalog source for [kigumi](https://github.com/kigumi/kigumi): it keeps a shallow clone of a git repository and hands the documents of its Backstage-style YAML files to the [`catalog`](../catalog/README.md) plugin through the `catalog-source.v1` capability. Like [`catalog-source-fs`](../catalog-source-fs/README.md) it has no mount, UI, API of its own or permissions; the catalog validates, merges and serves the documents, so entities here can refer to entities from other sources.

**Runtime requirement:** the `git` command line on `PATH`. The plugin refuses to start without it.

## Configuration

Set in `kigumi.yml` under the plugin's `config`.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `url` | string, required | | Repository to clone: `https://…`, `ssh://…`, `file://…` or scp-like `user@host:path`. |
| `branch` | string | the remote's default branch | Branch to follow. |
| `include` | array of globs | `["**/*.yaml", "**/*.yml"]` | Patterns relative to the repository root. `**` matches any number of directories, including none. Other segments use `*`, `?` and `[...]`. |
| `exclude` | array of globs | `[]` | Patterns, as for `include`, of files to skip even when included. |
| `interval` | string (Go duration) | `1m` | How often to fetch. Minimum `5s`. |

Hidden directories (names starting with `.`, including `.git`) are skipped.

```yaml
apiVersion: kigumi/v1

plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
  - name: catalog-source-git
    run: ./kigumi-plugins/catalog-source-git/bin/catalog-source-git
    config:
      url: git@git.example.com:platform/catalog.git
      branch: main
      include: ["**/catalog-info.yaml"]
      interval: 2m
```

### Credentials

Nothing secret goes in `kigumi.yml`. The plugin runs `git` with core's allowlisted environment (`HOME`, `PATH`, …), so it uses git's own setup under `HOME`: SSH keys in `~/.ssh` (with `~/.ssh/config`) for `ssh://` and `user@host:path`, a credential helper from `~/.gitconfig` for `https://`. Core does not pass `SSH_AUTH_SOCK` to managed plugins, so an SSH agent is not reachable; use a key without a passphrase, readable only by the user running kigumi, or run the plugin externally. Prompts are disabled (`GIT_TERMINAL_PROMPT=0`): a repository that needs a password nobody supplied fails instead of hanging. Credentials written into a URL (`https://user:token@host/…`) work but are discouraged; the plugin redacts them (`https://***@host/…`) wherever it shows the URL or git's messages: logs, problems and errors.

## How it fetches

The plugin needs a data directory: `KIGUMI_DATA_DIR`, which core creates for each managed plugin, or `-data-dir`. It declares `runtime.localFs`, so it runs as a managed child.

- On config it clones the repository with `git clone --depth 1` into `<data dir>/<hash of url and branch>` (cloning next to it and renaming, so a failed clone leaves nothing behind). A checkout from an earlier run with the same URL and branch is reused and fetched instead.
- Every `interval` it runs `git fetch --depth 1 origin <branch>` (or the remote's `HEAD`), `git reset --hard FETCH_HEAD` and `git clean -ffdx`, then reads the files again. When the commit changed it removes the old one (`git reflog expire --expire=now --all`, deletes the remote-tracking refs and runs `git gc --prune=now`), so the checkout stays the size of one commit however often the repository changes.
- Each git command has a 2 minute timeout. A failed fetch keeps the last checkout and its documents and adds a problem (`git fetch failed, serving commit <hash>: <git's message>`) until a fetch works again.
- A new config stops the fetch loop, waits for a running git command to stop and starts over.

Health is `503` until the first clone has been tried, then `200` whether or not it worked, so a bad URL shows as a problem in the catalog instead of holding up startup.

## `documents` (`catalog-source.v1`)

`GET /_kigumi/cap/catalog-source.v1/documents`, called by the catalog through core. Same shape as catalog-source-fs:

```json
{"items": [{"location": "services/payments.yaml", "line": 1, "document": {"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "payments"}}}],
 "problems": []}
```

- `items`: every non-empty YAML document of the matched files of the checkout, by path and then position. `location` is the path in the repository, `line` the 1-based line where the document starts, `document` the document as JSON.
- `problems`: unreadable files, invalid YAML and a failed fetch (with an empty `location`).
- `ETag`: `"<commit>-<hash of the body>"`, so it changes with the commit, `include`, `exclude` and problems. `If-None-Match` with it gives `304`.
- `503 source_unavailable` before configuration and until the first clone has worked; the message says why (git's message, redacted).

## Build and test

```sh
make build   # bin/catalog-source-git
make test    # go vet and go test
```

The tests create repositories in temporary directories and clone them over `file://`; they are skipped when `git` is not on `PATH`. Dependencies: Go standard library, `gopkg.in/yaml.v3` and the `git` CLI at run time. The file walking and YAML reading (`load.go`) are a copy of catalog-source-fs's, kept identical.
