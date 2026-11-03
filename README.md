# kigumi-plugins

First-party plugins for [kigumi](https://github.com/kigumi/kigumi), a minimal, plugin-first internal developer platform. Core stays small (routing, config, plugin lifecycle, identity signing); everything else, including login, is a plugin. This repository holds the plugins maintained alongside core.

## Plugins

| Plugin | Provides | Status | Description |
|---|---|---|---|
| `auth-basic` | `auth.v1` | in development | Username and password login. Users are kept in the plugin's data directory and managed with its `auth-basic users ...` CLI. Login form at `/auth/login` with a session cookie; HTTP Basic for API clients. |
| [`catalog`](catalog/README.md) | `catalog.v1` | in development | Software catalog merged from every catalog source, with a read-only UI at `/catalog`: entities, relations across sources, filters, graph and problems. Filters reads through `permission.v1` when a provider is installed. Requires `catalog-source.v1`. |
| [`catalog-source-fs`](catalog-source-fs/README.md) | `catalog-source.v1` | in development | Catalog source: Backstage-compatible YAML files in a directory. |
| [`catalog-source-git`](catalog-source-git/README.md) | `catalog-source.v1` | in development | Catalog source: Backstage-compatible YAML files in a git repository, cloned and fetched with the `git` CLI. |
| [`permission-rbac`](permission-rbac/README.md) | `permission.v1` | in development | Roles, role bindings and allow/deny policies with CEL conditions, read from YAML files. Default deny; read-only policy UI at `/permissions`. |
| [`ui-shell`](ui-shell/README.md) | `ui.v1` | in development | Page chrome (`<kigumi-shell>`), `kit.css` styles, icons and a home page at `/home/`. Optional; without it every plugin page still works, unstyled. |

More plugins will be added here as they are written.

## Try it

`examples/demo` runs all the plugins together (auth-basic, catalog with
catalog-source-fs and catalog-source-git, permission-rbac and ui-shell): login
with auth-basic, users, groups and software from the catalog-source-fs example
catalog plus a component from a local git repository that refers to them, and
permission-rbac policies from files and from the catalog. Build core (`make
build` in the kigumi repo), then:

```sh
KIGUMI=/path/to/kigumi/bin/kigumi examples/demo/run.sh
```

`run.sh` needs `git`. It builds the plugins, creates the users, commits
`examples/demo/git-catalog/` to a repository in `examples/demo/data/` for
catalog-source-git, and starts core on
http://127.0.0.1:8080. Log in as `alice` / `alicepass` (admins: sees everything)
or `bob` / `bobpass1` (dev: no `/permissions` page, no `tier: restricted`
components, no policy entities). Runtime data goes to `examples/demo/data/`;
delete it to start over. `/` now opens the shell home page (`ui-shell`), which lists every plugin UI.

Each plugin also has its own `examples/` directory:

| Path | What it is |
|---|---|
| `auth-basic/examples/` | Smallest setup: login only, users and groups kept by auth-basic, and a script that creates two users. |
| `catalog-source-fs/examples/catalog/` | Example catalog: groups, users, a system, components, and Role/RoleBinding/Policy entities in `kigumi-system` for the permission-rbac catalog source. |
| `permission-rbac/examples/policies/` | Starter policy set. |

## Naming

Authentication plugins are named `auth-<method>`, one plugin per login method:

- `auth-basic`: local username and password (in development)
- `auth-sso`: generic OIDC (planned)
- `auth-ms-entra`: Microsoft Entra ID (planned)

You install one auth plugin per deployment. Credentials stay with the auth plugin, in its own data directory. With `auth.users: catalog`, user profile and group membership come from catalog `User` and `Group` entities instead; if no catalog is installed, the auth plugin is the only source of identity.

Catalog sources are named `catalog-source-<where>` (`catalog-source-fs`, `catalog-source-git`): they provide `catalog-source.v1`, and the one `catalog` plugin merges all of them.

## Layout

One directory per plugin at the repository root, named after the plugin. Each plugin is its own Go module (`github.com/kigumi/kigumi-plugins/<plugin>`) with its own `README.md`, `Makefile` and tests. Plugins share no code with each other or with core; they talk to core only over the plugin protocol.

The root `Makefile` runs the same target in every plugin directory that has a `Makefile`:

```sh
make build   # builds each plugin to <plugin>/bin/<plugin>
make test    # runs each plugin's tests
```

With no plugin directories present, both targets do nothing.

## Using a plugin

Build the plugin, then point `kigumi.yml` at the binary with `run:` so core starts and supervises it as a managed child process:

```yaml
apiVersion: kigumi/v1

plugins:
  - name: auth-basic
    run: ./kigumi-plugins/auth-basic/bin/auth-basic
```

Core creates a private data directory for each managed plugin and passes it as `KIGUMI_DATA_DIR`. Plugins can also run as separate services and be registered with `url:` instead; see the kigumi specification for run modes. Each plugin's own README lists its configuration.

## Writing a plugin

A plugin is an HTTP server that speaks the kigumi plugin protocol. The full protocol is in sections 5 and 6 of the [kigumi specification](https://github.com/kigumi/kigumi/blob/main/SPEC.md). In short:

- In managed mode, core starts the process with these environment variables: `KIGUMI_PLUGIN_NAME`, `KIGUMI_LISTEN` (`unix:<absolute socket path>`), `KIGUMI_CORE` (core's local URL, for capability calls and the identity JWKS at `/_kigumi/jwks`), `KIGUMI_BASE_URL` (core's public URL, for links shown to users), `KIGUMI_TOKEN`, `KIGUMI_CONFIG` (JSON) and `KIGUMI_DATA_DIR`.
- `GET /_kigumi/manifest` returns the plugin manifest.
- `GET /_kigumi/health` returns 200 when ready and 503 before config is applied.
- `PUT /_kigumi/config` receives the validated JSON config.
- Capability endpoints live under `/_kigumi/cap/<capability>/*`. For example, `auth.v1` is `POST /_kigumi/cap/auth.v1/authenticate`, which returns `{"identity": {"sub": "...", "groups": [...]}}` or `{"identity": null}`. Capability contracts are OpenAPI files under `spec/capabilities/` in the kigumi repository.
- Every request from core carries `Authorization: Bearer <KIGUMI_TOKEN>`. Reject requests without it with 401.
- User data never goes in `kigumi.yml`; keep durable state in `KIGUMI_DATA_DIR`.

Checklist for a new plugin:

- [ ] Manifest served at `/_kigumi/manifest`
- [ ] Health endpoint (503 until configured)
- [ ] Config endpoint and `KIGUMI_CONFIG` handling
- [ ] Bearer token check on every request
- [ ] `README.md` describing configuration and behaviour
- [ ] `Makefile` with `build` (to `bin/<plugin>`) and `test`
- [ ] Tests, with `go vet ./...` and `go test ./...` clean

## Contributing

Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/), scoped by plugin, for example `feat(auth-basic): add users CLI`. Run `make test` before opening a pull request.
