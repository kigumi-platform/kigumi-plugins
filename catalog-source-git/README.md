# catalog-source-git

Loads catalog files from a git repository into the kigumi [catalog](../catalog/README.md). Keep your catalog in git, review changes in pull requests, and kigumi follows the branch.

## Features

- Any git host: HTTPS, SSH or local paths.
- Fetches on an interval, and keeps serving the last good commit if a fetch fails.
- Shows when each entity's file was created and last changed, and by whom, from the branch's commits.
- Old file contents are never fetched, and without history the clone stays the size of one commit.
- Entities can refer to entities from other sources.
- Backstage `catalog-info.yaml` files work as they are.

Needs the `git` command line on the host.

## Quick start

```yaml
plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
  - name: catalog-source-git
    run: ./kigumi-plugins/catalog-source-git/bin/catalog-source-git
    config:
      url: git@git.example.com:platform/catalog.git
      branch: main
      path: catalog
      include: ["**/catalog-info.yaml"]
```

Add one plugin entry per repository. Fetch errors and invalid YAML show on the catalog's Problems page.

## Configuration

| Key | Default | Description |
|---|---|---|
| `url` | required | Repository: `https://…`, `ssh://…`, `git@host:path` or `file://…` |
| `branch` | remote's default | Branch to follow |
| `path` | the whole repository | Folder to read, such as `catalog`. It cannot leave the repository, through `..` or a symlink |
| `include` | `["**/*.yaml", "**/*.yml"]` | Files to read, relative to `path`. `**` matches any number of directories |
| `exclude` | `[]` | Files to skip, relative to `path`, such as `drafts/**` |
| `interval` | `1m` | How often to fetch. At least `5s` |
| `editUrl` | none | Where a file is edited, as a pattern: the catalog then shows an Edit link on each entity. See below |
| `history` | `true` | Keep the branch's commits, so each entity shows when its file was created and last changed, and by whom. `false` keeps only the latest commit. See below |

Hidden directories such as `.git` are skipped, and so are symlinks to files outside `path`, which are listed as problems. Problems name files by their place in the repository, such as `catalog/broken.yaml`, whatever `path` is.

## Edit links

With `editUrl`, each entity's menu has an Edit link to its file in your git host. Placeholders: `{path}`, the file in the repository (such as `catalog/teams/org.yaml`, whatever `path` is); `{branch}`, the branch (set `branch` to use it); `{line}`, the line the entity starts on. The pattern must be an `https` or `http` URL with the placeholders after the host. kigumi does not work it out from `url`: hosts build these links differently.

| Host | `editUrl` |
|---|---|
| GitHub | `https://github.com/<org>/<repo>/edit/{branch}/{path}` |
| GitLab | `https://gitlab.com/<group>/<repo>/-/edit/{branch}/{path}` |
| Gitea, Forgejo | `https://<host>/<org>/<repo>/_edit/{branch}/{path}` |
| Bitbucket Cloud | `https://bitbucket.org/<workspace>/<repo>/src/{branch}/{path}?mode=edit` |
| Azure DevOps | `https://dev.azure.com/<org>/<project>/_git/<repo>?path=/{path}&version=GB{branch}` |

The link is shown to everyone who may read the entity; your git host decides who may change the file.

## History

With `history` on (the default), the plugin clones every commit of the branch but only the latest version of each file (a blobless clone), and reads the log once per new commit. Each entity's page then shows when its file was created and last changed, and by whom: the git author's name, never their email address. A file holding several entities gives them all the same times. A renamed file counts as new from the rename.

On a very large repository the first clone and the log take longer; set `history: false` to keep a shallow clone of the latest commit, and entities show no times. Turning it on or off clones the repository again.

## Credentials

Keep credentials out of `kigumi.yml`. The plugin uses git's own setup in the home directory of the user running kigumi:

- **SSH:** a key in `~/.ssh`, without a passphrase, readable only by that user. SSH agents aren't reachable.
- **HTTPS:** a credential helper in `~/.gitconfig`.

git never prompts. A repository that needs a missing password fails, shown as a problem. Credentials written in the URL are hidden from logs and messages, but avoid them.

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="catalog-source-git"`, and [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too. What the catalog makes of its answers is the catalog's `catalog_source_*`.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `catalog_source_git_fetches_total` | counter | `result` (`success`, `error`) | Clones and fetches of the repository, one each `interval` |
| `catalog_source_git_fetch_duration_seconds` | histogram | | How long a clone or fetch takes, failed ones included, up to the 2-minute limit |
| `catalog_source_git_last_fetch_success_timestamp_seconds` | gauge | | When the repository was last cloned or fetched well, as Unix seconds: while fetches fail, the catalog serves the commit from then |

## Development

```sh
make build
make test     # skipped without git
```
