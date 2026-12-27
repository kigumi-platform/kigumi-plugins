# kigumi-plugins

First-party plugins for [kigumi](https://kigumi.sadman.xyz/kigumi), the plugin-first internal developer platform.

kigumi core only routes requests, runs plugins and signs identities. Everything people use is a plugin from this repository: sign-in, the software catalog, permissions, workflows and the UI. Install the ones you need, swap the ones you don't like, and add your own.

> **Status:** in active development. APIs and config may change.

## Try it

The demo runs every plugin together, with sign-in, a sample catalog, policies and workflows. You need Go, git and curl, and kigumi checked out next to this repository. In either repository:

```sh
make demo
```

Open http://127.0.0.1:8080 and sign in:

| User | Password | Sees |
|---|---|---|
| `alice` | `alicepass` | Everything, as an admin |
| `bob` | `bobpass1` | What the `dev` group may see |
| `carol@example.com` | `carolpass` | The same as bob, through single sign-on |
| Guest | | Home, kigumi's docs and API docs |

The [demo guide](examples/demo/README.md) has what to try, the ports, and how to stop and reset. To run kigumi from container images, see [Compose](examples/compose/README.md), or [several replicas](examples/ha/README.md) for high availability.

To build your own portal from an empty folder, follow [Getting started](../kigumi/docs/getting-started.md). [Concepts](../kigumi/docs/concepts.md) explains the words these docs use.

## Install a plugin

Build the plugins, then add the ones you want to `kigumi.yml`:

```sh
make build    # each plugin goes to <plugin>/bin/<plugin>
```

```yaml
apiVersion: kigumi/v1

plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
  - name: catalog-source-git
    run: ./kigumi-plugins/catalog-source-git/bin/catalog-source-git
    config:
      url: https://git.example.com/platform/catalog.git
```

kigumi starts each plugin, restarts it if it fails and gives it a private data directory. Each plugin's README lists its settings. A plugin can also run [as a separate service](../kigumi/docs/plugins/running.md).

**Check the config** before you deploy, such as in CI:

```sh
kigumi validate -c kigumi.yml
```

It checks every plugin's settings and dependencies and starts nothing. For completion and errors in your editor, `kigumi schema -c kigumi.yml` prints a JSON Schema. Both read the `bin/plugin.yml` next to each binary, which `make build` writes. A plugin also prints it with `--manifest`.

## Guides

| You want to | Read |
|---|---|
| Set up Vault or OpenBao for production | [Secrets](guides/secrets.md) |
| Back up what plugins keep | [Backup](guides/backup.md) |
| Write conditions and templates in config and catalog files | [Expressions](guides/expressions.md) |
| Let a form field suggest values | [Pickers](guides/pickers.md) |
| Connect repositories, and tell CI what a change touches | [Repositories](guides/repositories.md) |
| Take in events from CI and deploy tools, and act on them | [Events](guides/events.md) |

## Plugins

### Sign-in

Install several at once. People choose on one sign-in page.

| Plugin | What it does |
|---|---|
| [auth-oidc](auth-oidc/README.md) | Single sign-on with any OpenID Connect provider, such as Keycloak, Entra ID, Google or Dex |
| [auth-basic](auth-basic/README.md) | Usernames and passwords, managed from the command line |
| [auth-guest](auth-guest/README.md) | Read-only guest access |
| [auth-token](auth-token/README.md) | API tokens for people's scripts, and service accounts for CI |

### Software catalog

Backstage `catalog-info.yaml` files work as they are.

| Plugin | What it does |
|---|---|
| [catalog](catalog/README.md) | Services, APIs, resources, teams and people, with search and a relations graph |
| [catalog-source-git](catalog-source-git/README.md) | Loads catalog files from a git repository |
| [catalog-source-fs](catalog-source-fs/README.md) | Loads catalog files from a directory |
| [catalog-source-signins](catalog-source-signins/README.md) | Adds the people who sign in, and their groups, when your files don't have them |
| [catalog-source-ical](catalog-source-ical/README.md) | Loads calendars as schedules: holidays, maintenance windows, freezes |
| [catalog-api-docs](catalog-api-docs/README.md) | Interactive OpenAPI docs on API pages |
| [catalog-validation](catalog-validation/README.md) | Your own rules for catalog entities, shown as problems and checked in CI |
| [catalog-defaults](catalog-defaults/README.md) | Fills in fields that entities leave out, such as an `env` label |

### Workflows and deployments

| Plugin | What it does |
|---|---|
| [workflows](workflows/README.md) | Guided forms that start runs, and the runs on entity pages |
| [workflow-dagu](workflow-dagu/README.md) | Runs workflows on [Dagu](https://github.com/dagucloud/dagu) |
| [deployments](deployments/README.md) | A Deployments tab: what is live in each environment, and what was before |
| [deployment-source-workflows](deployment-source-workflows/README.md) | Shows the runs of deploy Workflows as deployments |

### Repositories, registries and events

| Plugin | What it does |
|---|---|
| [scm](scm/README.md) | Connects git hosts: starts workflows on pushes and pull requests, and shows pull requests and branches |
| [registry](registry/README.md) | Connects artifact registries: starts workflows on new images, and shows images and tags |
| [event-intake](event-intake/README.md) | Takes in events from CI, deploy, test and incident tools |

### Secrets

| Plugin | What it does |
|---|---|
| [secrets](secrets/README.md) | Shows which secrets teams have, how they are and what uses them, never their values |
| [secret-store-vault](secret-store-vault/README.md) | Connects Vault and OpenBao: which secrets a team has and how they are, never their values |

### Docs

TechDocs sites with `mkdocs.yml` work as they are.

| Plugin | What it does |
|---|---|
| [docs](docs/README.md) | A Docs page with search, and a Docs tab on the entities they are about |
| [docs-source-git](docs-source-git/README.md) | Serves pages from git repositories |
| [docs-source-fs](docs-source-fs/README.md) | Serves pages from folders |
| [diagram-d2](diagram-d2/README.md) | Draws D2 diagrams in pages |

### Notifications and calendar

| Plugin | What it does |
|---|---|
| [notifications](notifications/README.md) | Each person's inbox, and routing for teams |
| [notify-email](notify-email/README.md) | Notifications by email |
| [notify-webhook](notify-webhook/README.md) | Notifications and events to webhooks that teams declare in the catalog |
| [calendar](calendar/README.md) | One calendar of schedules and of plugins' events |

### Audit

| Plugin | What it does |
|---|---|
| [audit](audit/README.md) | Search, follow and export the audit trail, and check that nothing in it was changed |
| [audit-sink-s3](audit-sink-s3/README.md) | Keeps a copy in S3 or a compatible store, locked if you want |
| [audit-sink-syslog](audit-sink-syslog/README.md) | Sends a copy to syslog |
| [audit-sink-http](audit-sink-http/README.md) | Sends a copy to a log service, such as a SIEM |

### Platform

| Plugin | What it does |
|---|---|
| [permission-rbac](permission-rbac/README.md) | Roles, bindings and policies. What isn't allowed is denied |
| [ui-shell](ui-shell/README.md) | Look and navigation, your branding, the home page and sign-in page |
| [picker-static](picker-static/README.md) | Fixed lists to pick from, such as cloud regions |
| [api-docs](api-docs/README.md) | Interactive docs for kigumi's own APIs |

## How they fit together

```mermaid
flowchart TB
    user(["Browser / CLI"]) --> core(["kigumi core<br/><small>routing · identity · capability proxy</small>"])

    subgraph signin["Sign-in"]
        direction LR
        oidc("auth-oidc")
        basic("auth-basic")
        guest("auth-guest")
    end

    subgraph platform["Platform"]
        direction LR
        rbac("permission-rbac")
        shell("ui-shell")
        apiref("api-docs")
        calendar("calendar")
    end

    subgraph catalogArea["Software catalog"]
        catalog("catalog")
        srcgit("catalog-source-git")
        srcfs("catalog-source-fs")
        srcsign("catalog-source-signins")
        srcical("catalog-source-ical")
        apidocs("catalog-api-docs")
    end

    subgraph wf["Workflows"]
        workflows("workflows")
        wfdagu("workflow-dagu")
        deploys("deployments")
        depwf("deployment-source-workflows")
    end

    subgraph docsArea["Docs"]
        docs("docs")
        docsgit("docs-source-git")
        docsfs("docs-source-fs")
    end

    subgraph external["External systems"]
        direction LR
        idp[("Identity provider")]
        git[("Git")]
        dagu[("Dagu")]
        cal[("Calendars")]
    end

    core -- "auth.v1" --> signin
    core -- "permission.v1 · ui.v1" --> platform
    core --> catalog
    catalog -- "catalog-source.v1" --> srcgit & srcfs & srcsign & srcical
    core -- "signin-observer.v1" --> srcsign
    catalog -- "catalog-entity-ui.v1" --> apidocs & workflows & docs & deploys
    docs -- "docs-source.v1" --> docsgit & docsfs
    workflows -- "workflow.v1" --> wfdagu
    deploys -- "deployment-source.v1" --> depwf
    depwf -- "workflow.v1" --> wfdagu
    oidc --> idp
    srcgit & docsgit --> git
    srcical --> cal
    wfdagu --> dagu

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#2563eb2e,stroke:#2563eb,stroke-width:2px
    classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
    classDef catalog fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef workflow fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px
    classDef docs fill:#65a30d1f,stroke:#65a30d,stroke-width:1.5px
    classDef platform fill:#d977061f,stroke:#d97706,stroke-width:1.5px
    classDef ext fill:#64748b1a,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
    linkStyle default stroke:#94a3b8,stroke-width:1.5px
    class user user
    class core core
    class oidc,basic,guest signin
    class catalog,srcgit,srcfs,srcsign,srcical,apidocs catalog
    class workflows,wfdagu,deploys,depwf workflow
    class docs,docsgit,docsfs docs
    class rbac,shell,apiref,calendar platform
    class idp,git,dagu,cal ext
    style signin fill:#db27770a,stroke:#db277780,stroke-width:1px
    style platform fill:#d977060a,stroke:#d9770680,stroke-width:1px
    style catalogArea fill:#7c3aed0a,stroke:#7c3aed80,stroke-width:1px
    style wf fill:#16a34a0a,stroke:#16a34a80,stroke-width:1px
    style docsArea fill:#65a30d0a,stroke:#65a30d80,stroke-width:1px
    style external fill:#64748b0a,stroke:#64748b80,stroke-width:1px
```

Each arrow is a contract, from the plugin that uses it to the ones that provide it. All calls go through core. The picture shows the main plugins. Most of them also use `catalog.v1` and `permission.v1`.

## Build your own

A plugin is an HTTP server that speaks kigumi's plugin protocol, in any language. Start with the [plugin guide](../kigumi/docs/plugin-development.md). In Go, use the [SDK](sdk/README.md).

Each plugin here is a Go module of its own, with a README, a Makefile and tests. They share the SDK and no other code. Names follow a pattern:

- `auth-<method>` for sign-in methods
- `catalog-source-<where>` for catalog sources
- `workflow-<engine>` for workflow engines

## Contributing

```sh
make test     # every plugin's tests
make smoke    # runs the demo and uses every plugin, checking each API contract
make demo     # try a change by hand
```

`make smoke` and `make demo` build kigumi from the repository next to this one, `../kigumi`. Set `KIGUMI` to use another binary. Stop the demo before `make smoke`: both use the [same ports](examples/demo/README.md#services-and-ports).

A commit message is a sentence with what changes, then a body with the reason. Sign your commits.

## License

Apache License 2.0: see [LICENSE](LICENSE) and [NOTICE](NOTICE). Bundled third-party fonts and icons keep their own licenses, in the LICENSE files beside them (`ui-shell/web/LICENSE-fonts`, `ui-shell/web/LICENSE-icons`).
