# catalog-source-git

Loads catalog files from a git repository into the kigumi [catalog](../catalog/README.md). Keep your catalog in git, review changes in pull requests, and kigumi follows the branch.

## Features

- Any git host: HTTPS, SSH or local paths.
- Fetches on an interval, and keeps serving the last good commit if a fetch fails.
- Shows when each entity's file was created and last changed, and by whom, from the branch's commits.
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
| `path` | the whole repository | Folder to read, such as `catalog`. It can't leave the repository, through `..` or a symlink |
| `include` | `["**/*.yaml", "**/*.yml"]` | Files to read, relative to `path`. `**` matches any number of directories |
| `exclude` | `[]` | Files to skip, relative to `path`, such as `drafts/**` |
| `interval` | `1m` | How often to fetch. At least `5s` |
| `editUrl` | none | Where a file is edited, for [Edit links](#edit-links) |
| `history` | `true` | Keep the branch's commits, for the [history](#history) of each entity |

Hidden directories such as `.git` are skipped. So are symlinks to files outside `path`, which show as problems. Problems name files by their place in the repository, such as `catalog/broken.yaml`, whatever `path` is.

## Edit links

Set `editUrl`, and each entity's menu has an Edit link to its file in your git host. Pick your host's pattern:

| Host | `editUrl` |
|---|---|
| GitHub | `https://github.com/<org>/<repo>/edit/{branch}/{path}` |
| GitLab | `https://gitlab.com/<group>/<repo>/-/edit/{branch}/{path}` |
| Gitea, Forgejo | `https://<host>/<org>/<repo>/_edit/{branch}/{path}` |
| Bitbucket Cloud | `https://bitbucket.org/<workspace>/<repo>/src/{branch}/{path}?mode=edit` |
| Azure DevOps | `https://dev.azure.com/<org>/<project>/_git/<repo>?path=/{path}&version=GB{branch}` |

| Placeholder | Becomes |
|---|---|
| `{path}` | The file's place in the repository, such as `catalog/teams/org.yaml`, whatever `path` is. |
| `{branch}` | The branch. Set `branch` to use it. |
| `{line}` | The line the entity starts on. |

The pattern must be an `https` or `http` URL, with placeholders only after the host.

Everyone who can read the entity sees the link. Your git host decides who can change the file.

## History

Each entity's page shows when its file was created and last changed, and by whom. It is the git author's name, never their email address.

- Entities in the same file have the same times.
- A renamed file counts as new from the rename.

The plugin fetches every commit of the branch, but only the latest version of each file. It reads the log once for each new commit.

On a very large repository, the first clone and the log take longer. Set `history: false` to keep only the latest commit. Entities then show no times. Changing this clones the repository again.

## Credentials

Keep credentials out of `kigumi.yml`. The plugin uses git's own setup, in the home directory of the user that runs kigumi:

- **SSH:** a key in `~/.ssh`, without a passphrase, that only that user can read. SSH agents can't be reached.
- **HTTPS:** a credential helper in `~/.gitconfig`.

git never asks for a password. If one is missing, the fetch fails and shows as a problem. Credentials in the URL are hidden from logs and messages, but avoid them.

## Metrics

The plugin serves its metrics to core, which adds them to `/_kigumi/metrics` with `plugin="catalog-source-git"`. It also serves [the SDK's](../sdk/README.md#the-sdks-metrics). How the catalog gets on with this source is in the catalog's own `catalog_source_*`.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `catalog_source_git_fetches_total` | counter | `result` (`success`, `error`) | Clones and fetches of the repository, one each `interval` |
| `catalog_source_git_fetch_duration_seconds` | histogram | | How long a clone or fetch takes, failed ones included, up to the 2-minute limit |
| `catalog_source_git_last_fetch_success_timestamp_seconds` | gauge | | When the repository was last cloned or fetched well, in Unix seconds. While fetches fail, the catalog serves the commit from then |

## Development

```sh
make build
make test     # skipped without git
```
