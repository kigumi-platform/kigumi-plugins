# kigumi-plugins

First-party plugins for [kigumi](https://kigumi.sadman.xyz/kigumi), a minimal, plugin-first internal developer platform. Core stays small (routing, config, plugin lifecycle, identity signing); everything else, including login, is a plugin. This repository holds the plugins maintained alongside core.

## Plugins

| Plugin | Provides | Status | Description |
|---|---|---|---|
| [`api-docs`](api-docs/README.md) | none | in development | Documentation of kigumi's own APIs at `/api-docs`: core, the plugins' APIs (the catalog's and those published with manifest `api.openapi`) and the capability contracts, rendered with a bundled [Scalar](https://scalar.com). Requests can be tried with the signed-in session. |
| [`auth-basic`](auth-basic/README.md) | `auth.v1` | in development | Username and password login. Users are kept in the plugin's data directory and managed with its `auth-basic users ...` CLI. Login form at `/auth/login` with a session cookie; HTTP Basic for API clients. |
| [`auth-guest`](auth-guest/README.md) | `auth.v1` | in development | Guest access: "Continue as guest" on the sign-in page (`mode: optional`), or everyone not signed in (`mode: auto`). Core signs the guest identity (`group:default/guest`); policies decide what guests may do. |
| [`auth-oidc`](auth-oidc/README.md) | `auth.v1` | in development | Single sign-on with any OpenID Connect provider (Keycloak, Authentik, Entra ID, Google, Dex): authorization code flow with PKCE, ID tokens verified with the standard library, server-side sessions. |
| [`catalog`](catalog/README.md) | `catalog.v1` | in development | Software catalog merged from every catalog source, with a read-only UI at `/catalog`: entities, relations across sources, filters, graph and problems. Filters reads through `permission.v1` when a provider is installed. Requires `catalog-source.v1`. |
| [`catalog-api-docs`](catalog-api-docs/README.md) | `catalog-entity-ui.v1` | in development | Definition tab on catalog `API` entities of type `openapi`, rendering `spec.definition` with a bundled [Scalar](https://scalar.com), read-only. |
| [`catalog-dagu`](catalog-dagu/README.md) | `catalog-entity-ui.v1` | in development | Workflow runs card and Workflows tab on catalog entities, listing [Dagu](https://github.com/dagucloud/dagu) runs matched by labels built from the entity's fields, read-only. |
| [`workflow-dagu`](workflow-dagu/README.md) | `workflow.v1` | in development | Starts catalog Workflows in [Dagu](https://github.com/dagucloud/dagu). |
| [`workflows`](workflows/README.md) | | in development | The Workflows page: a form page by page, a review, then a run in the Workflow's engine. |
| [`catalog-source-fs`](catalog-source-fs/README.md) | `catalog-source.v1` | in development | Catalog source: Backstage-compatible YAML files in a directory. |
| [`catalog-source-git`](catalog-source-git/README.md) | `catalog-source.v1` | in development | Catalog source: Backstage-compatible YAML files in a git repository, cloned and fetched with the `git` CLI. |
| [`permission-rbac`](permission-rbac/README.md) | `permission.v1` | in development | Roles, role bindings and allow/deny policies with CEL conditions, read from YAML files. Default deny; read-only policy UI at `/permissions`. |
| [`ui-shell`](ui-shell/README.md) | `ui.v1` | in development | Page chrome (`<kigumi-shell>`), `kit.css` styles, icons, a home page at `/home/` and the sign-in chooser at `/home/login` when there are several ways to sign in. Optional; without it every plugin page still works, unstyled. |

More plugins will be added here as they are written.

## Try it

`examples/demo` runs all the plugins together: three ways to sign in (single
sign-on through [Dex](https://dexidp.io) with auth-oidc, passwords with
auth-basic, guests with auth-guest) on ui-shell's sign-in page, users, groups
and software from the catalog-source-fs example catalog plus a component from
a local git repository that refers to them, and permission-rbac policies from
files and from the catalog, and [Dagu](https://github.com/dagucloud/dagu)
workflow runs with catalog-dagu, started from the Workflows page. It needs only
Go, git and curl.
Build core (`make build`
in the kigumi repo), then:

```sh
KIGUMI=/path/to/kigumi/bin/kigumi examples/demo/run.sh
```

`run.sh` builds the plugins and Dex (pinned in `examples/demo/tools/go.mod`;
the first build takes a while), creates the users, commits
`examples/demo/git-catalog/` to a repository in `examples/demo/data/` for
catalog-source-git, starts Dex on 127.0.0.1:5556 and core on
http://127.0.0.1:8080, and stops Dex again when core exits. The sign-in page
offers:

| Button | Sign in as | Sees |
|---|---|---|
| Sign in with Dex | `carol@example.com` / `carolpass` (Dex asks for the email) | group dev, like bob |
| Username and password | `alice` / `alicepass` | group admins: everything, including `/permissions` |
| | `bob` / `bobpass1` | group dev: no `/permissions`, no `tier: restricted` components, no policy entities |
| Continue as guest | nobody | components, APIs, systems and domains in the catalog, nothing else |

Runtime data goes to `examples/demo/data/`; delete it to start over. `/`
opens the shell home page (`ui-shell`), which lists every plugin UI.

Each plugin also has its own `examples/` directory:

| Path | What it is |
|---|---|
| `auth-basic/examples/` | Smallest setup: login only, users and groups kept by auth-basic, and a script that creates two users. |
| `catalog-source-fs/examples/catalog/` | Example catalog: groups, users, a system, components, and Role/RoleBinding/Policy entities in `kigumi-system` for the permission-rbac catalog source. |
| `permission-rbac/examples/policies/` | Starter policy set. |

## Naming

Authentication plugins are named `auth-<method>`, one plugin per login method:

- `auth-basic`: local username and password (in development)
- `auth-oidc`: generic OpenID Connect single sign-on (in development)
- `auth-guest`: guest access (in development)

Install as many as you need: core asks each `auth.v1` provider in `kigumi.yml` order (those whose cookies the request carries first), and with two or more login pages it sends people who are not signed in to ui-shell's chooser. List `auth-guest` last. Credentials stay with each auth plugin, in its own data directory or the identity provider. With `auth.users: catalog`, user profile and group membership come from catalog `User` and `Group` entities instead; if no catalog is installed, the auth plugin is the only source of identity.

Catalog sources are named `catalog-source-<where>` (`catalog-source-fs`, `catalog-source-git`): they provide `catalog-source.v1`, and the one `catalog` plugin merges all of them.

## Layout

One directory per plugin at the repository root, named after the plugin. Each plugin is its own Go module (`kigumi.sadman.xyz/kigumi-plugins/<plugin>`) with its own `README.md`, `Makefile` and tests. Plugins share no code with each other or with core; they talk to core only over the plugin protocol. The one exception is [`sdk/`](sdk/README.md), libraries for plugins (one directory per language), which Go plugins here use through a `replace` directive.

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

A plugin is an HTTP server that speaks the kigumi plugin protocol. The full protocol is in sections 5 and 6 of the [kigumi specification](https://kigumi.sadman.xyz/kigumi) (`SPEC.md`). In short:

- In managed mode, core starts the process with these environment variables: `KIGUMI_PLUGIN_NAME`, `KIGUMI_LISTEN` (`unix:<absolute socket path>`), `KIGUMI_CORE` (core's local URL, for capability calls and the identity JWKS at `/_kigumi/jwks`), `KIGUMI_BASE_URL` (core's public URL, for links shown to users), `KIGUMI_TOKEN`, `KIGUMI_CONFIG` (JSON) and `KIGUMI_DATA_DIR`.
- `GET /_kigumi/manifest` returns the plugin manifest.
- `GET /_kigumi/health` returns 200 when ready and 503 before config is applied.
- `PUT /_kigumi/config` receives the validated JSON config.
- Capability endpoints live under `/_kigumi/cap/<capability>/*`. For example, `auth.v1` is `POST /_kigumi/cap/auth.v1/authenticate`, which returns `{"identity": {"sub": "...", "groups": [...]}}`, `{"identity": null}` or `{"guest": true}` (core signs the guest identity). An auth provider's manifest also has an `auth` section: `label` (its button on the sign-in chooser), `cookies` (the session cookies it sets; core asks it about requests carrying them and strips them from requests to other plugins) and `anonymous` (whether to ask it about requests nobody else recognised). Capability contracts are OpenAPI files under `spec/capabilities/` in the kigumi repository.
- Every request from core carries `Authorization: Bearer <KIGUMI_TOKEN>`. Reject requests without it with 401.
- User data never goes in `kigumi.yml`; keep durable state in `KIGUMI_DATA_DIR`.
- A plugin that restricts what users may do lists `permission.v1` in `optional`, declares the permissions it checks in the manifest's `permissions`, and asks `POST /_kigumi/cap/permission.v1/authorize` with the user's identity (the Go SDK's `authz` package does this). No provider means permissions are off; any other failure denies.

Checklist for a new plugin:

- [ ] Manifest served at `/_kigumi/manifest`
- [ ] Health endpoint (503 until configured)
- [ ] Config endpoint and `KIGUMI_CONFIG` handling
- [ ] Bearer token check on every request
- [ ] Declared and checked permissions, if users may be restricted
- [ ] `README.md` describing configuration and behaviour
- [ ] `Makefile` with `build` (to `bin/<plugin>`) and `test`
- [ ] Tests, with `go vet ./...` and `go test ./...` clean

## Contributing

Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/), scoped by plugin, for example `feat(auth-basic): add users CLI`. Run `make test` before opening a pull request.
