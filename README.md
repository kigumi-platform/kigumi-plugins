# kigumi-plugins

First-party plugins for [kigumi](https://kigumi.sadman.xyz/kigumi), the plugin-first internal developer platform.

kigumi core only routes, runs plugins and signs identities. Everything people use (sign-in, the software catalog, permissions, workflows, the UI) is a plugin from this repository. Install the ones you need, swap the ones you don't like, and add your own next to them.

> **Status:** in active development. APIs and config may change.

## Plugins

### Sign-in

| Plugin | What it does |
|---|---|
| [auth-oidc](auth-oidc/README.md) | Single sign-on with any OpenID Connect provider: Keycloak, Entra ID, Google, Authentik, Dex |
| [auth-basic](auth-basic/README.md) | Username and password accounts, managed from the command line |
| [auth-guest](auth-guest/README.md) | Read-only guest access, opt-in or for everyone |
| [auth-token](auth-token/README.md) | API tokens: scripts and tools call kigumi's API as the user who made the token, CI pipelines as a service account their team owns |

Install several at once. Users pick on one sign-in page.

### Software catalog

| Plugin | What it does |
|---|---|
| [catalog](catalog/README.md) | Catalog of services, APIs, resources, teams and people, with search, filters and a relations graph |
| [catalog-source-git](catalog-source-git/README.md) | Loads catalog files from a git repository |
| [catalog-source-fs](catalog-source-fs/README.md) | Loads catalog files from a directory |
| [catalog-source-signins](catalog-source-signins/README.md) | Lists the users who sign in, and their groups, where your own catalog files do not |
| [catalog-source-ical](catalog-source-ical/README.md) | Loads calendars, from iCalendar feeds or CalDAV, as schedules: holidays, maintenance windows, freezes |
| [catalog-api-docs](catalog-api-docs/README.md) | Interactive OpenAPI docs on catalog API pages |

Backstage `catalog-info.yaml` files work as they are.

### Workflows

| Plugin | What it does |
|---|---|
| [workflows](workflows/README.md) | Self-service workflows: guided forms that start runs, from a Workflows page or an entity's page, and their runs, graphs and logs on entity pages |
| [workflow-dagu](workflow-dagu/README.md) | Runs workflows on [Dagu](https://github.com/dagucloud/dagu) |
| [deployments](deployments/README.md) | A Deployments tab: what is live in each environment and what went before, from your deploy tools, with a grid of where a component runs |
| [deployment-source-workflows](deployment-source-workflows/README.md) | Deployments from the runs of deploy Workflows, on any workflow engine |

### Docs

| Plugin | What it does |
|---|---|
| [docs](docs/README.md) | Documentation pages of catalog Documentation entities: a Docs page with search, the pages with their navigation, and a tab on the entities they document |
| [docs-source-git](docs-source-git/README.md) | Serves documentation pages from git repositories on the hosts you allow |
| [docs-source-fs](docs-source-fs/README.md) | Serves documentation pages from folders |
| [diagram-d2](diagram-d2/README.md) | Draws D2 diagrams in docs pages, on the server, in kigumi's colours |

TechDocs sites with `mkdocs.yml` work as they are.

### Audit

| Plugin | What it does |
|---|---|
| [audit](audit/README.md) | An Audit page and an Audit tab on catalog entities: core's audit trail of recent weeks to search, follow live and export, each event's place in the signed chain checked, and bundles auditors verify |
| [audit-sink-s3](audit-sink-s3/README.md) | Keeps core's audit trail in S3 or a compatible store, under Object Lock when asked |
| [audit-sink-syslog](audit-sink-syslog/README.md) | Sends core's audit trail to syslog (RFC 5424), over TLS by default |
| [audit-sink-http](audit-sink-http/README.md) | Posts core's audit trail as JSON lines to a log service, such as a SIEM |

### Platform

| Plugin | What it does |
|---|---|
| [permission-rbac](permission-rbac/README.md) | Roles, bindings and allow/deny policies with conditions. Default deny |
| [ui-shell](ui-shell/README.md) | Shared look and navigation, your branding, home page and sign-in page |
| [picker-static](picker-static/README.md) | Pickers of fixed lists from its configuration, such as cloud regions or machine sizes, for pages and Workflow fields, optionally limited to groups |
| [catalog-validation](catalog-validation/README.md) | Rules as code: ValidationRule entities, CEL checks every entity they match must pass, shown as problems and failing `kigumi catalog validate` in review |
| [catalog-defaults](catalog-defaults/README.md) | Defaults as code: DefaultRule entities fill in the fields an entity left out, such as an `env` label from its namespace, the same for every source |
| [notifications](notifications/README.md) | Notifications hub: plugins notify people and teams, teams route theirs as code, and each person's inbox keeps what they were sent |
| [calendar](calendar/README.md) | One calendar of the catalog's schedules, such as holidays and business hours, and of plugins' events, such as maintenance windows, in layers each person turns on and off |
| [notify-email](notify-email/README.md) | Email for notifications, over SMTP, to people who opt in and to teams' mailboxes |
| [notify-webhook](notify-webhook/README.md) | Webhooks for notifications: teams declare them as catalog entities and route to them by policy, signed as Standard Webhooks |
| [event-intake](event-intake/README.md) | Delivery events from CI, deploy, test and incident tools as CDEvents, each tied to its catalog entity and checked against who sent it, for Workflows' triggers and event subscriptions |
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

Each arrow is a contract, labelled with its capability, from the plugin that uses it to the ones that provide it. All calls go through core. Most plugins also use `catalog.v1` and `permission.v1`, left out to keep the picture readable.

## Try it

The demo runs every plugin together, with sign-in, a sample catalog, policies and workflows. It needs Go, git and curl, with kigumi checked out next to this repository. In either repository:

```sh
make demo
```

Open http://127.0.0.1:8080 and sign in as:

| User | Password | Sees |
|---|---|---|
| `alice` | `alicepass` | Everything, as an admin |
| `bob` | `bobpass1` | What the `dev` group may see |
| `carol@example.com` | `carolpass` | Same as bob, through single sign-on (Dex) |
| Guest | | Only the home page |

Dagu, the workflow engine, is at http://127.0.0.1:8090 (`admin` / `adminpass`).

The [demo guide](examples/demo/README.md) has what to try, ports, and how to stop and reset.

## Install a plugin

Build it, then add it to `kigumi.yml`:

```sh
make build    # builds every plugin to <plugin>/bin/<plugin>, with its manifest in bin/plugin.yml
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

kigumi starts and supervises each plugin and gives it a private data directory. What each keeps there, and what to back up, is in [Backup](guides/backup.md). Plugins can also run as separate services; see the [kigumi docs](https://kigumi.sadman.xyz/kigumi). Each plugin's README lists its settings. `kigumi validate -c kigumi.yml` checks every plugin's `config` against its schema, its mount and the dependencies, from the `bin/plugin.yml` next to each binary, without starting anything: run it in CI before a deploy. A plugin prints the same manifest with `--manifest`. `kigumi schema -c kigumi.yml` turns the same files into a JSON Schema of `kigumi.yml`, for completion and errors in your editor.

Conditions and templates you write in config and catalog files, CEL in permission-rbac and `{name}`-style field templates in the Dagu plugins and workflows, are in [Expressions](guides/expressions.md). How a form field suggests values, and how to add a picker, is in [Pickers](guides/pickers.md). Declaring repositories, telling CI what a change touches and who owns it, and how tools act on repositories are in [Repositories](guides/repositories.md). Taking events from CI, git hosts and deploy tools, and starting workflows or calling other tools on them, is in [Events](guides/events.md).

## Build your own

A plugin is any HTTP server that speaks the kigumi plugin protocol, in any language. Start with the plugin guide, `docs/plugin-development.md` in the [kigumi repository](https://kigumi.sadman.xyz/kigumi). Go plugins can use the [SDK](sdk/README.md).

Every plugin here is a separate Go module with its own README, Makefile and tests, and shares no code with the others. Naming:

- `auth-<method>` for sign-in methods
- `catalog-source-<where>` for catalog sources
- `workflow-<engine>` for workflow engines

## Contributing

```sh
make test     # runs every plugin's tests
make smoke    # the demo with the contract check in enforce mode, driven through every plugin
make demo     # the demo, to try a change by hand
```

`make smoke` and `make demo` build kigumi from the core repository next to this one (`../kigumi`), or use `KIGUMI`. `make smoke` needs the demo's ports (8080, 8090, 5556) free.

Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/), scoped by plugin: `feat(auth-basic): add users CLI`.

## License

Apache License 2.0: see [LICENSE](LICENSE) and [NOTICE](NOTICE). Bundled third-party fonts and icons keep their own licenses, in the LICENSE files beside them (`ui-shell/web/LICENSE-fonts`, `ui-shell/web/LICENSE-icons`).
