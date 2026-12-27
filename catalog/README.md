# catalog

The software catalog for [kigumi](https://kigumi.sadman.xyz/kigumi): every service, API, resource, system, team and person in one place, with who owns what and how it all connects.

## Features

- **One catalog from many sources:** git repositories, directories, calendars and more. Entities can refer to each other across sources.
- **Backstage compatible:** `catalog-info.yaml` files work as they are.
- **Find anything:** search and filter by kind, type, owner, lifecycle, tag, namespace and your [stars](#starred-entities).
- **Relations graph:** explore what an entity owns, depends on and belongs to.
- **Entity pages you can shape:** other plugins add tabs and cards. [Layouts and tones](#entity-pages) arrange them, and colour production apart from dev.
- **Permission aware:** people see only what they can read, and never the names of the rest.
- **Problems page:** invalid YAML, broken references, loops, unreachable sources and broken rules, with file and line.
- **[Entity defaults](docs/defaults-and-checks.md#entity-defaults):** plugins fill in what files leave out, such as an `env` label.
- **[Sign-in from the catalog](#sign-in-from-the-catalog):** groups and profiles can come from `User` and `Group` entities.
- **[Entity picker](#entity-picker):** forms anywhere suggest entities as people type.
- **[Entity status](#entity-status)** and **[live changes](#live-changes)** for plugins that act on entities.

## Quick start

```yaml
plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
  - name: catalog-source-git
    run: ./kigumi-plugins/catalog-source-git/bin/catalog-source-git
    config:
      url: https://git.example.com/platform/catalog.git
```

Install one or more [sources](#sources), then open `/catalog`.

## Entities

```yaml
apiVersion: kigumi/v1
kind: Component
metadata:
  name: payments
  title: Payments
  description: Card payments service
  labels: {env: prod}
spec:
  type: service
  lifecycle: production
  owner: team-a
  system: shop
  dependsOn: [ledger, resource:default/postgres]
  providesApis: [payments-api]
```

- [Entity kinds](docs/kinds.md): what each kind is for, its fields and an example.
- [Entity files](docs/file-format.md): how to write refs, and the relations they make.

Backstage files (`apiVersion: backstage.io/v1alpha1`) load as they are.

### Check files before you merge

Run this in CI, on a file or a directory:

```sh
kigumi catalog validate catalog-info.yaml
```

It reports what this plugin would, and what the [entity contract](../../kigumi/docs/catalog-entities.md) says is wrong.

| Add | To |
|---|---|
| `--catalog <dir>` | Check names and refs against the rest of the catalog too. |
| `--extra-kind-schemas <dir>` | Add the schemas of kinds that aren't built in, such as permission-rbac's. |
| `--server <url>` | Check [against the running catalog](docs/defaults-and-checks.md#check-files), with its defaults and validators. |

### Completion in your editor

```sh
kigumi catalog schema > catalog.schema.json
```

Start each file with `# yaml-language-server: $schema=./catalog.schema.json`. You get completion, and errors as you type.

- `--kind Component` writes the schema of one kind.
- `--server <url>` writes the schema the running kigumi applies, with its extra kinds.

## Sources

```mermaid
flowchart LR
    subgraph sources["Catalog sources"]
        git("catalog-source-git")
        fs("catalog-source-fs")
    end

    subgraph catalog["catalog"]
        merge("Merge<br/><small>first source wins</small>") --> check("Validate<br/>resolve refs") --> rel("Relations") --> index[("Index")]
    end

    git & fs -- "catalog-source.v1" --> merge
    index --> filter{{"Permission filter<br/><small>catalog.entity.read</small>"}}
    filter --> ui(["/catalog pages"])
    filter --> api(["catalog.v1 API"])
    check -. "bad YAML, broken refs" .-> problems("Problems page")

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#2563eb2e,stroke:#2563eb,stroke-width:2px
    classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
    classDef catalog fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef workflow fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px
    classDef platform fill:#d977061f,stroke:#d97706,stroke-width:1.5px
    classDef ext fill:#64748b1a,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
    linkStyle default stroke:#94a3b8,stroke-width:1.5px
    class git,fs,merge,check,rel,index catalog
    class filter platform
    class ui,api user
    class problems ext
    style sources fill:#7c3aed0a,stroke:#7c3aed80,stroke-width:1px
    style catalog fill:#7c3aed0a,stroke:#7c3aed80,stroke-width:1px
```

The catalog reads every installed source:

| Source | Reads from |
|---|---|
| [catalog-source-git](../catalog-source-git/README.md) | A git repository |
| [catalog-source-fs](../catalog-source-fs/README.md) | A directory |
| [catalog-source-ical](../catalog-source-ical/README.md) | Calendars, as `Schedule` entities |
| [catalog-source-signins](../catalog-source-signins/README.md) | The people who sign in, as `User` and `Group` entities |

Add as many as you need. If two sources define the same entity, the first in `kigumi.yml` wins, and the other shows as a problem. Calendars and sign-ins are the exception: they give way to your own files without a problem.

[How sources are read](docs/reference.md#sources) has the timing, and what happens when one is down.

## Entity pages

Each entity has an Overview with its details and relations, a relations graph, its dependencies, and tabs and cards from other plugins.

- **Its menu** shows the source as YAML or JSON. With an `editUrl` on catalog-source-git or catalog-source-fs, it also has an Edit link to the file in your git host, in a new tab.
- **The Metadata card** shows when the definition was created and last changed, and by whom. catalog-source-git reads that from the commits. The API has it as `history`.
- **Who created it, and with which Workflow,** shows when the annotations `kigumi/created-by` and `kigumi/created-with` name them. A workflow-dagu template can write both: see [Say who created it](../workflow-dagu/docs/writing-dags.md#say-who-created-it).
- **Refs** show a preview card when you point at them or tab to them, with what you can read of the entity ([`<kigumi-entity-ref>`](../ui-shell/docs/plugin-pages.md#kigumi-entity-ref)).
- **Your own User page** has a **Settings** button beside its title, for your theme, time zone, notifications and tokens. Only you see it.

You decide how pages look:

```yaml
config:
  entityPage:
    layouts:
      - name: services
        match: {kinds: [component], types: [service]}
        tabs: [catalog/relations, catalog/dependencies, workflows/workflows, workflows/runs]
    tones:
      - name: prod
        match: {labels: {env: prod}}
        tone: danger
        badge: "env: prod"
        banner: Production environment. Make changes with care.
```

- [Entity pages](docs/entity-pages.md): layouts, tones, and empty tabs.
- [Entity page extensions](docs/entity-extensions.md): add tabs and cards from your plugin.

### Entity status

Plugins that act on an entity report what they see as conditions ([`entity-status.v1`](../../kigumi/spec/capabilities/entity-status.v1/openapi.yml)). An OutgoingWebhook has `Ready` and `Delivering`, for example. They show under **Status** on the entity's page.

- Every plugin that acts on the entity reports `Ready`, its summary. It comes first.
- When one is a problem, the section is open and takes the colour of the worst. A problem is a condition that is `False`, unless its `severity` is `Info`.
- When the entity has changed since the report, the status shows as possibly out of date.
- Nobody edits a status. The catalog keeps them in its store, by plugin, and works out the transition times. They go when the entity goes.

## Kind colours and icons

Each built-in kind has its own colour and icon in the list, on entity pages and in the relations graph.

A kind of another group, such as permission-rbac's `Policy`, shows the icon its schema names, one of [kigumi's](../ui-shell/docs/plugin-pages.md#icons):

```yaml
x-kigumi-kind: Policy
x-kigumi-api-version: rbac.kigumi/v1
x-kigumi-icon: shield
```

The catalog gives each group one of six muted tones. A group's kinds share it, and their icons tell them apart. None looks like a built-in kind, and every tone is readable in the light and dark themes.

A plugin can't choose its colour, since two plugins could choose the same one. You can change a kind's or a group's tone and icon with [`kindStyles`](#kind-styles).

## Sign-in from the catalog

With `auth.users: catalog` in `kigumi.yml`, sign-in plugins only check credentials. Each person's groups and profile come from the catalog `User` with their user name:

```yaml
apiVersion: kigumi/v1
kind: User
metadata:
  name: alice
spec:
  profile:
    displayName: Alice Example
    email: alice@example.com
  memberOf: [team-a]
```

## Entity picker

Use the catalog's picker in any form field that takes an entity:

```html
<kigumi-picker name="user"><input name="approver"></kigumi-picker>
<kigumi-picker source="catalog/entity" kind="User,Group"><input name="owner"></kigumi-picker>
<kigumi-picker source="catalog/entity" kind="group" relation="hasMember:me"><input name="team"></kigumi-picker>
```

It suggests entities the person can read, best match first. An [entity selector](../../kigumi/docs/catalog-entities/selectors.md) narrows it.

Core's named pickers `user`, `group` and `serviceaccount` use it by default. Prefer a name: `source` holds the plugin's name, so it breaks when the catalog plugin is renamed, and a named picker doesn't.

- [Entity picker reference](docs/picker.md): every parameter, and what a suggestion holds.
- [Pickers guide](../guides/pickers.md): using and writing pickers.

## Starred entities

Star an entity with the button beside its title. Your starred entities then come first:

- **In the entity picker,** and in every picker that asks the catalog for them, such as the workflows plugin's. With nothing typed you get your first ten, under Starred. With text you get every starred match, then the rest.
- **On the entity list,** under the Starred filter (`?starred=true`). It shows once you have starred something you can read.

You need read access to star an entity, and can have at most 200 stars. Guests and service accounts have none.

A star stays when its entity goes, or when you can no longer read it. It is hidden until both are back, and still counts towards the 200. You can always unstar.

The plugin keeps stars in its [database](../../kigumi/docs/configuration/database.md): PostgreSQL, or a SQLite file in its data directory. While it is down, the catalog works on without stars. Plugins can use the [stars API](docs/reference.md#stars-api).

## Live changes

When sources change what the catalog serves, it publishes `catalog.entity.changed.v1` for each entity created, updated or deleted. Permissions, webhooks, notification routing, workflows, validation and docs then act in moments, not at their next poll. With several replicas of the catalog, one of them publishes, once all of them serve the change. If that one stops, the next publishes exactly what is missing. The [`catalog.v1` contract](../../kigumi/spec/capabilities/catalog.v1/openapi.yml) describes the event.

## Permissions

With [permission-rbac](../permission-rbac/README.md) or another permission plugin installed:

| Permission | Allows |
|---|---|
| `catalog.entity.read` | Seeing an entity. It is checked for each one, so lists, counts, relations and filters show only what the person can read. |
| `catalog.entity.discover` | Finding an entity without reading it: that it exists, its title and its owner. |
| `catalog.problems.read` | Seeing every problem. Without it, people see the problems of entities they can read. |

Without a permission plugin, everyone signed in sees everything.

[Permissions in detail](docs/permissions.md) covers what is hidden, what discovery shows, and what happens when the permission plugin is down.

## Health

The Status page shows these conditions:

| Condition | `True` when |
|---|---|
| `Configured` | The plugin has its config. Needed for traffic. |
| `SourcesListed` | The sources are listed, and each has answered once, even with an error. Needed for traffic. |
| `Complete` | Every source and defaults provider has answered well once. |
| `Loaded` | No document failed to load. The message counts entities, warnings and errors. |
| `KindStyles` | No two groups share a tone, and no two kinds of a group share an icon. |

## Metrics

The catalog serves its metrics to core, which adds them to `/_kigumi/metrics` with `plugin="catalog"` ([operations](../../kigumi/docs/operations/metrics.md)):

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `catalog_search_duration_seconds` | histogram | `op` (`suggest`, `lookup`, `query`) | How long a search takes, with its permission checks. `suggest` and `lookup` are the entity picker's, `query` is `queryEntities`. Refused requests don't count. |
| `catalog_search_results` | histogram | `op` | How many items a search answers |
| `catalog_picker_lookup_values_total` | counter | `state` ([below](#looked-up-values)) | Values the entity picker looked up, as forms do for saved ones |
| `catalog_entities` | gauge | `kind` | Entities in the catalog now, by kind ref, such as `component` or `policy.rbac.kigumi` |
| `catalog_problems` | gauge | `severity` (`error`, `warning`) | Problems shown now, the catalog's and its validators' |
| `catalog_complete` | gauge | | 1 once every source and defaults provider has answered. Plugins that act on an entity being absent wait for it. |
| `catalog_source_fetches_total` | counter | `source`, `result` (`changed`, `unchanged`, `error`) | Requests to a source for its documents. `unchanged` is a `304`. |
| `catalog_source_fetch_duration_seconds` | histogram | `source` | How long a source takes to answer |
| `catalog_source_up` | gauge | `source` | 1 when the source's last answer was good. While 0, the catalog keeps its last good documents. |
| `catalog_source_last_success_timestamp_seconds` | gauge | `source` | When the source last answered well, in Unix seconds: how old its documents can be |
| `catalog_validator_runs_total` | counter | `validator`, `result` (`success`, `error`) | Requests to a validator to check every entity of its kinds. While one is in error, its problems are missing. |

It also serves [the SDK's metrics](../sdk/README.md#the-sdks-metrics), such as its calls to core in `http_client_request_duration_seconds`.

### Looked-up values

The `state` of `catalog_picker_lookup_values_total`:

| State | The value |
|---|---|
| `shown` | Is offered. |
| `limited` | Can be found but not read. |
| `not_offered` | Can be read, but the picker's parameters leave it out. |
| `not_usable` | Fails the field's `requires` permission. |
| `missing` | Is gone, or can't be read. An example is a Workflow field that still names a deleted entity. |

## Configuration

| Key | Default | Description |
|---|---|---|
| `refresh` | `10s` | How often to check sources for changes. At least `1s`. |
| `extraKindSchemas` | `[]` | Schemas of [kinds that aren't built in](#extra-kinds): files, or directories of `*.yaml`, `*.yml` and `*.json`, relative to kigumi's working directory |
| `kindStyles` | `{}` | The tone and icon of [other groups' kinds](#kind-styles) |
| `pickerCreateHref` | unset | Where the entity picker's ["Create new" link](docs/picker.md#a-create-new-link) goes: a path such as `/catalog/new`, or an http(s) URL. Unset, there is no link. |
| `globalNamespaces` | `[]` | Namespaces whose rules apply to the whole catalog, such as `[kigumi-system]`. At most 50. [Who can write there matters](#global-namespaces). |
| `hierarchy.warnDepth` | `32` | How many levels deep an entity can be nested before it gets a [warning](docs/reference.md#problems), from 1 to 10000 |
| `entityList.defaults` | `{}` | The entity list's [filters when it opens](#list-filters), such as `{kind: Component}` |
| `entityPage.empty` | `hide` | Whether a plugin's tab or card shows when it has nothing for the entity: `hide` or `show`. See [Empty tabs and cards](docs/entity-pages.md#empty-tabs-and-cards). |
| `entityPage.layouts` | `[]` | How entity pages arrange tabs and cards. See [Entity page layout](docs/entity-pages.md#entity-page-layout). |
| `entityPage.tones` | `[]` | How entity pages are coloured. See [Entity tones](docs/entity-pages.md#entity-tones). |

### Extra kinds

Every kind that isn't built in needs a schema:

```yaml
config:
  extraKindSchemas: [./kigumi-plugins/permission-rbac/schemas]   # Role, RoleBinding and Policy
```

The kinds then load, their ref fields make relations, and [checks](docs/defaults-and-checks.md#check-files) hold their entities to the schema. [Other kinds](../../kigumi/docs/catalog-entities/other-kinds.md) shows how to write one.

### Kind styles

```yaml
config:
  kindStyles:
    rbac.kigumi: {tone: plum}                 # a group
    policy.rbac.kigumi: {icon: lock}          # one kind; comes before its group's
```

- **`tone`:** `slate`, `sage`, `clay`, `plum`, `sand` or `pine`.
- **`icon`:** one of [kigumi's icons](../ui-shell/docs/plugin-pages.md#icons).

Without it, up to six groups each get their own tone, the same in every catalog with those groups. When two kinds of a group share an icon, or two groups a tone, the `KindStyles` condition names them. Set one apart here. Built-in kinds keep their own colour and icon.

### Global namespaces

Rules in these namespaces can set defaults for every entity, and who owns and can see it. Give write access to them only to the people who run kigumi, with repository permissions, CODEOWNERS and RBAC.

`default` is refused: everyone writes entities there. The catalog sends the list to every defaults provider. [Fields only you can fill in](docs/defaults-and-checks.md#fields-only-global-rules-can-fill-in) lists what a rule elsewhere can't set.

### List filters

`entityList.defaults` takes `kind`, `type`, `owner`, `lifecycle`, `tag`, `namespace` and `starred`. Any value of `starred` shows the person's [starred entities](#starred-entities). A default that matches nothing the person can read falls back to All.

## Reference

- [Entity kinds](docs/kinds.md) and [entity files](docs/file-format.md)
- [Entity pages](docs/entity-pages.md) and [entity page extensions](docs/entity-extensions.md)
- [Catalog reference](docs/reference.md): sources, the API, search and problems
- [Permissions](docs/permissions.md)
- [Defaults and checks](docs/defaults-and-checks.md)
- [Entity picker](docs/picker.md)

## Development

```sh
make build
make test
```
