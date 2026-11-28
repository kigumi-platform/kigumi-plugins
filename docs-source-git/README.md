# docs-source-git

Serves documentation pages from git repositories to the [docs](../docs/README.md) plugin. A Documentation entity names a repository and a folder in it; only the repositories you allow can be read.

For folders on kigumi's host, use [docs-source-fs](../docs-source-fs/README.md).

## Features

- Any repository on the hosts you allow, such as everything of your organisation on GitHub.
- Private repositories with a token, sent only to the repositories its rule names.
- Shallow clones without a working copy: only the files served are downloaded, never files over 8 MiB.
- Pages follow the repository within `interval`, no restart.
- Choose files with include and exclude patterns, for all repositories or for those of a rule.
- Edit links: each page links to its file in your git host's editor.

## Quick start

```yaml
plugins:
  - name: docs-source-git
    run: ./kigumi-plugins/docs-source-git/bin/docs-source-git
    config:
      allowed:
        - host: github.com
          repos: ["my-org/*"]
          credentials:
            tokenFile: /run/secrets/github-token
          editUrl: https://github.com/{repo}/edit/{ref}/{path}
        - host: "*.git.example.com"
```

A Documentation entity then names its pages as `git:<repository URL>#<folder>`:

```yaml
apiVersion: kigumi/v1
kind: Documentation
metadata:
  name: payments-guide
spec:
  type: guide
  owner: team-payments
  source: git:https://github.com/my-org/payments#docs
```

Add `?ref=<branch or tag>` after the URL for another branch than the default one: `git:https://github.com/my-org/payments?ref=release#docs`.

## Configuration

| Key | Default | Description |
|---|---|---|
| `allowed` | required | Repositories Documentation entities may point at. The first rule that matches a repository applies |
| `allowed[].host` | required | `github.com`, `*.example.com` (its subdomains) or `*` (any host), with `:port` for another port |
| `allowed[].repos` | all | Repositories on the host, such as `my-org/*`; `**` also matches nested groups |
| `allowed[].exclude` | `[]` | Added to `exclude` for these repositories |
| `allowed[].allowHttp` | `false` | Also allow `http://` URLs, without TLS. Not with `credentials` |
| `allowed[].editUrl` | none | Where these repositories' files are edited, such as `https://github.com/{repo}/edit/{ref}/{path}`: the docs plugin then shows an Edit link on each page. See [Edit links](#edit-links) |
| `allowed[].credentials` | none | `tokenFile`, the absolute path of a file holding a token, and `username` (`x-access-token` by default; GitLab wants `oauth2`) |
| `include` | `["**/*.md", "**/*.png", "**/*.jpg", "**/*.jpeg", "**/*.gif", "**/*.svg", "**/*.webp", "**/mkdocs.yml", "**/mkdocs.yaml"]` | Files to serve, relative to the repository. `**` matches any number of folders |
| `exclude` | `["**/.env*", "**/*.pem", "**/*.key"]` | Files never to serve, relative to the repository, such as `docs/drafts/**` |
| `interval` | `1m` | How long a fetched repository is used before it is fetched again. At least `5s` |

Hidden files and folders, symlinks and files over 8 MiB are never served.

## Edit links

With `editUrl`, each page's menu has an Edit link to its file in your git host. Placeholders: `{repo}`, the repository's path (such as `my-org/payments`); `{ref}`, the `?ref` of `spec.source`, or else the repository's default branch; `{path}`, the file in the repository (such as `docs/guide/start.md`, whatever the folder). The pattern must be an `https` or `http` URL with the placeholders after the host. Since one rule can cover a whole host, write the pattern with `{repo}` rather than one repository.

| Host | `editUrl` |
|---|---|
| GitHub | `https://github.com/{repo}/edit/{ref}/{path}` |
| GitLab | `https://gitlab.com/{repo}/-/edit/{ref}/{path}` |
| Gitea, Forgejo | `https://<host>/{repo}/_edit/{ref}/{path}` |
| Bitbucket Cloud | `https://bitbucket.org/{repo}/src/{ref}/{path}?mode=edit` |
| Azure DevOps | `https://dev.azure.com/{repo}?path=/{path}&version=GB{ref}` (`{repo}` is `<org>/<project>/_git/<repo>`, as in its clone URL) |

The link is shown to everyone who may read the page; your git host decides who may change the file.

## Security

Anyone who can edit the catalog chooses `spec.source`, so this plugin decides what may be read:

- Only `https` (and `http` where a rule allows it), only the hosts and repositories of `allowed`, and no redirects.
- A rule with a wildcard host never reaches private, loopback or link-local addresses. Name an internal host exactly to allow it.
- git runs without the host's own setup: no `~/.gitconfig`, credential helpers, `.netrc` or SSH keys. Without `credentials`, repositories are read anonymously.
- A token is sent only to the repositories its rule matches. A rule with `credentials` and no `repos` serves every repository the token can read to everyone who may read the catalog, so name `repos`.

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="docs-source-git"`, and [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `docs_source_git_fetches_total` | counter | `result` (`success`, `source_not_found`, `source_unreachable`, `error`) | Clones and fetches of a repository, each at most once an `interval`, when a page asks for it; `source_not_found` is also a repository the credentials cannot read |
| `docs_source_git_fetch_duration_seconds` | histogram | | How long a clone or fetch takes, failed ones included |
| `docs_source_git_clones` | gauge | | Repositories and refs kept cloned now, at most 100 |

## Development

```sh
make build
make test
```
