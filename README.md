<img src="ui-shell/web/logo.svg" alt="" width="72">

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

The [demo guide](examples/demo/README.md) has what to try, the ports, and how to stop and reset. To run kigumi from container images, see [Compose](examples/compose/README.md), or [several replicas](examples/ha/README.md) for high availability. For a cluster, see [Kubernetes](examples/kubernetes/README.md). To see how much your machine can carry, run the [load test](examples/load/README.md).

To build your own portal from an empty folder, follow [Getting started](../kigumi/docs/getting-started.md). [Concepts](../kigumi/docs/concepts.md) explains the words these docs use.

## Install a plugin

Install the plugins you want, then add them to `kigumi.yml`:

```sh
export GOBIN="$PWD/bin"
go install kigumi.sadman.xyz/kigumi-plugins/catalog@latest
go install kigumi.sadman.xyz/kigumi-plugins/catalog-source-git@latest
```

```yaml
apiVersion: kigumi/v1

plugins:
  - name: catalog
    run: bin/catalog
    trustRoot: true
  - name: catalog-source-git
    run: bin/catalog-source-git
    config:
      url: https://git.example.com/platform/catalog.git
```

kigumi starts each plugin, restarts it if it fails and gives it a private data directory. Each plugin's README lists its settings. Its examples run the plugin from a checkout of this repository after `make build`: put your own path there. There are [container images](../kigumi/docs/containers.md) too. A plugin can also run [as a separate service](../kigumi/docs/plugins/running.md).

**Check the config** before you deploy, such as in CI:

```sh
kigumi validate -c kigumi.yml
```

It checks every plugin's settings and dependencies and starts nothing. For completion and errors in your editor, `kigumi schema -c kigumi.yml` prints a JSON Schema. Both read the `plugin.yml` next to each binary, which `make build` writes. After `go install`, [keep a copy](../kigumi/docs/configuration/plugins.md#keep-a-copy-of-the-manifest) of what the plugin prints with `--manifest`.

## Guides

| You want to | Read |
|---|---|
| Set up Vault or OpenBao for production | [Secrets](guides/secrets.md) |
| See which plugins provide and use each contract | [How plugins connect](guides/contracts.md) |
| Back up what plugins keep | [Backup](guides/backup.md) |
| Connect repositories, and tell CI what a change touches | [Repositories](guides/repositories.md) |
| Set a standard for services, and see which ones meet it | [Scorecards](guides/scorecards.md) |
| Find software that is out of support, and move off it in time | [End of life](guides/end-of-life.md) |
| Know what software is in your images and services | [Turn on SBOMs](guides/sboms.md) |
| Decide which security problems to fix first, and by when | [Fix what matters first](guides/security.md) |
| Scan every image that runs, each night | [Scan your images](guides/scan-images.md) |
| Take in events from CI and deploy tools, and act on them | [Events](guides/events.md) |
| Write conditions and templates in config and catalog files | [Expressions](guides/expressions.md) |
| Let a form field suggest values | [Pickers](guides/pickers.md) |
| Look up the rules of a Workflow's `entity` and `picker` fields | [Workflow fields](guides/workflow-fields.md) |
| Suggest values from your own plugin | [Writing pickers](guides/writing-pickers.md) |

## Plugins

### Sign-in and access

Install several ways to sign in at once. People choose on one sign-in page.

| Plugin | What it does |
|---|---|
| [auth-oidc](auth-oidc/README.md) | Single sign-on with any OpenID Connect provider, such as Keycloak, Entra ID, Google or Dex |
| [auth-basic](auth-basic/README.md) | Usernames and passwords, managed from the command line |
| [auth-guest](auth-guest/README.md) | Read-only guest access |
| [auth-token](auth-token/README.md) | API tokens for people's scripts, and service accounts for CI |
| [permission-rbac](permission-rbac/README.md) | Roles, bindings and policies. What isn't allowed is denied |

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
| [catalog-defaults](catalog-defaults/README.md) | Fills in fields that entities leave out, such as an `env` label |
| [catalog-validation](catalog-validation/README.md) | Your own rules for catalog entities, shown as problems and checked in CI |
| [scorecards](scorecards/README.md) | Measures services against your standards, such as Production ready |
| [end-of-life](end-of-life/README.md) | Tells which services run software that is out of support, or soon will be |
| [software-source-prometheus](software-source-prometheus/README.md) | Finds the versions of databases and clusters in the metrics of [Prometheus](https://prometheus.io) |
| [security](security/README.md) | Tells which security problems to fix first in what each team runs, and by when |
| [scan-upload](scan-upload/README.md) | Takes the results of security scanners, and SBOMs, from CI or by hand |
| [sonarqube](sonarqube/README.md) | Shows code quality from [SonarQube](https://www.sonarsource.com/products/sonarqube/), and gives its security problems to security |
| [dependencytrack](dependencytrack/README.md) | Shows components that break your license and other policies, from [Dependency-Track](https://dependencytrack.org/), and gives its vulnerabilities to security |

### Workflows and deployments

| Plugin | What it does |
|---|---|
| [workflows](workflows/README.md) | Guided forms that start runs, and the runs on entity pages |
| [workflow-dagu](workflow-dagu/README.md) | Runs workflows on [Dagu](https://github.com/dagucloud/dagu) |
| [deployments](deployments/README.md) | A Deployments tab: what is live in each environment, and what was before |
| [deployment-source-workflows](deployment-source-workflows/README.md) | Shows the runs of deploy Workflows as deployments |
| [deployment-source-argocd](deployment-source-argocd/README.md) | Shows what [Argo CD](https://argo-cd.readthedocs.io) has live, its health and its history |

### Repositories, registries and events

| Plugin | What it does |
|---|---|
| [scm](scm/README.md) | Connects git hosts: starts workflows on pushes and pull requests, and shows pull requests and branches |
| [registry](registry/README.md) | Connects artifact registries: starts workflows on new images, shows images and tags, and tells what software images contain |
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

### User interface

| Plugin | What it does |
|---|---|
| [ui-shell](ui-shell/README.md) | Look and navigation, your branding, the home page and sign-in page |
| [picker-static](picker-static/README.md) | Fixed lists to pick from, such as cloud regions |
| [api-docs](api-docs/README.md) | Interactive docs for kigumi's own APIs |

## How they fit together

```mermaid
flowchart TB
    user(["Browser, CLI"]):::user --> core(["<b>kigumi core</b><br/>routing, identity,<br/>calls between plugins"]):::core

    core -- "auth.v1" --> signin("<b>Sign-in</b><br/>auth-oidc<br/>auth-basic<br/>auth-guest"):::signin
    core -- "permission.v1<br/>ui.v1" --> platform("<b>Platform</b><br/>permission-rbac<br/>ui-shell<br/>api-docs<br/>calendar"):::platform
    core -- "catalog.v1" --> catalog("<b>Catalog</b><br/>catalog<br/>catalog-api-docs"):::plugin

    catalog -- "catalog-<br/>source.v1" --> sources("<b>catalog-source-</b><br/>git, fs,<br/>signins, ical"):::plugin
    catalog -- "catalog-<br/>entity-ui.v1" --> docs("<b>Docs</b><br/>docs"):::docs
    catalog -- "catalog-<br/>entity-ui.v1" --> workflows("<b>Workflows</b><br/>workflows<br/>deployments"):::workflow

    docs -- "docs-source.v1" --> docsources("<b>docs-source-</b><br/>git, fs"):::docs
    workflows -- "workflow.v1" --> engine("<b>Engines</b><br/>workflow-dagu"):::workflow

    signin --> idp[("Identity<br/>provider")]:::ext
    sources & docsources --> git[("Git, files,<br/>calendars")]:::ext
    engine --> dagu[("Dagu")]:::ext

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
    classDef platform fill:#d977061f,stroke:#d97706,stroke-width:1.5px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef workflow fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px
    classDef docs fill:#0d94881f,stroke:#0d9488,stroke-width:1.5px
    classDef ext fill:#64748b14,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
```

An arrow with a name is a contract, from what uses it to the plugins that provide it. All calls go through core. The picture shows the main plugins. [How plugins connect](guides/contracts.md) has every contract, which plugins provide it, and the contracts of each plugin. Most of them also use `catalog.v1` and `permission.v1`.

## Build your own

A plugin is an HTTP server that speaks kigumi's plugin protocol, in any language. Start with the [plugin guide](../kigumi/docs/plugin-development.md). In Go, use the [SDK](sdk/README.md).

Each plugin here is a Go module of its own, with a README, a Makefile and tests. They share the SDK and no other code. Their names tell what they do:

| Plugin | Name | Such as |
|---|---|---|
| Adds a feature | A plain name | `catalog`, `workflows` |
| Only connects a tool to one contract | `<contract>-<tool>` | `catalog-source-git`, `auth-oidc` |
| Shows a tool on pages of its own, and can feed other plugins | The tool, or the kind of tool | `registry`, `scm` |

## Contributing

Issues and pull requests are welcome. [Contributing](CONTRIBUTING.md) covers setting up, the checks to run and how commits are written. Report security problems [privately](SECURITY.md).

## License

Apache License 2.0: see [LICENSE](LICENSE) and [NOTICE](NOTICE). Bundled third-party fonts and icons keep their own licenses, in the LICENSE files beside them (`ui-shell/web/LICENSE-fonts`, `ui-shell/web/LICENSE-icons`).
