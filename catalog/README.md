# catalog

The software catalog for [kigumi](https://kigumi.sadman.xyz/kigumi): every service, API, resource, system, team and person in one place, with who owns what and how it all connects.

## Features

- **One catalog from many sources:** git repositories, directories and more, merged into one. Entities can refer to each other across sources.
- **Backstage compatible:** `catalog-info.yaml` files work as they are.
- **Find anything:** search and filter by kind, type, owner, lifecycle, tag, namespace and your stars.
- **Relations graph:** explore what an entity owns, depends on and belongs to.
- **Extensible entity pages:** other plugins add tabs and cards, such as API docs or workflow runs.
- **Layouts and tones:** arrange pages per kind or team, and colour production apart from dev.
- **Permission aware:** people see only the entities they may read, and are never shown names they can't.
- **Problems page:** invalid YAML, broken references, loops such as a domain inside itself, and unreachable sources, with file and line, and the rules of the plugins that own each kind (`entity-validator.v1`), such as a notification policy routing to another team's webhook.
- **Entity defaults:** plugins fill in what entity files leave out (`entity-defaults.v1`), such as an `env` label from the namespace, only where a file has no value, never into rules and policies, and each field is marked with who filled it. See [Entity defaults](docs/reference.md#entity-defaults).
- **Sign-in from the catalog:** groups and profiles can come from catalog `User` and `Group` entities.
- **Entity picker:** forms anywhere suggest entities as you type, best first, through `picker.v1`; any [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors) narrows it.
- **Live changes:** each time sources change what the catalog serves, it tells core's event hub which entities were created, updated or deleted (`catalog.entity.changed.v1`), so plugins that read the catalog, such as permissions, webhooks, notification routing, workflows, validation and docs, act on a change in moments instead of at their next poll.
- **Entity status:** plugins that act on entities report what they observe about each as conditions (`entity-status.v1`, such as an OutgoingWebhook's `Ready` and `Delivering`), shown under **Status** on the entity's page, each plugin's `Ready` (its summary, which every plugin acting on the entity reports) first, open and coloured by the worst when one is a problem (`False`, unless its `severity` is `Info`); nobody edits them. They live in memory, kept by plugin, the transition times its own; one the entity changed after shows as possibly out of date, and an entity's go with it.
- **Health conditions:** its health check reports `Configured` and `SourcesListed` (which gate traffic), `Complete` (every source has answered) and `Loaded` (entities, warnings and errors), shown on core's Status page.
- **Starred entities:** star what you use, and find it first in every picker and under the list's Starred filter.
- **Your own page:** a person's User page has a **Settings** button beside its title, for them only, opening their Settings (theme, time zone, notifications, tokens).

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

Kinds: `Component`, `API`, `Resource`, `System`, `Domain`, `Group`, `User`, `ServiceAccount`, `Workflow` and `Documentation`.

- [Entity kinds](docs/kinds.md): what each kind is for and its fields
- [Entity files](docs/file-format.md): refs, short forms and the relations computed from them

Backstage files (`apiVersion: backstage.io/v1alpha1`) load as they are. Check files in CI, before they reach the catalog, with `kigumi catalog validate catalog-info.yaml` (or a directory): it reports what this plugin would and what kigumi's [entity contract](../../kigumi/docs/catalog-entities.md) says is wrong, by the same rules, and with `--catalog <dir>` also names and refs against the rest of the catalog; `--extra-kind-schemas <dir>` adds the schemas of kinds that are not built in, such as permission-rbac's. For editors, `kigumi catalog schema > catalog.schema.json` writes the contract as one JSON Schema; start a file with `# yaml-language-server: $schema=./catalog.schema.json` for completion and errors as you type. `--kind Component` writes one kind's schema, and `--server <url>` the schema the running kigumi applies, its extra kinds' included (see [kinds and schema](docs/reference.md#kinds-and-schema)).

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

The catalog reads every installed catalog source:

| Source | Reads from |
|---|---|
| [catalog-source-git](../catalog-source-git/README.md) | A git repository |
| [catalog-source-fs](../catalog-source-fs/README.md) | A directory |

Add as many as you need. If two sources define the same entity, the first in `kigumi.yml` wins and the other shows as a problem.

## Entity pages

Each entity has an Overview with its details and relations, a relations graph, its dependencies, and tabs and cards from other plugins. Its menu shows the entity's source as YAML or JSON and, when its source is configured with an `editUrl` (catalog-source-git and catalog-source-fs), an Edit link to its file in your git host, opening in a new tab. Its Metadata card shows when its definition was created and last changed, and by whom, when the source says (catalog-source-git reads it from the commits; the API has it as `history`). It also shows who created the entity with which Workflow when its `kigumi/created-by` and `kigumi/created-with` annotations say, as a workflow-dagu template can write them ([Run params](../workflow-dagu/README.md#run-params)). Admins decide how pages look:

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

See [Entity pages](docs/entity-pages.md) for layouts, tones and building extensions.

## Kind colours and icons

Each built-in kind has its own colour and icon, in the list, on entity pages and in the relations graph, picked so no two are mistaken in the light theme or the dark. A kind of another group, such as permission-rbac's `Policy`, shows the icon its schema names, one of kigumi's:

```yaml
x-kigumi-kind: Policy
x-kigumi-api-version: rbac.kigumi/v1
x-kigumi-icon: shield
```

and its group's colour, one of six muted tones the catalog gives out, so a group's kinds share a colour, their icons tell them apart, and none looks like a built-in kind. A plugin does not choose colours: two plugins choosing would clash sooner or later, and the catalog keeps every tone readable on both themes. The operator may set a kind's or a group's tone or icon (`kindStyles`); what still clashes shows on the Status page.

## Sign-in from the catalog

With `auth.users: catalog` in `kigumi.yml`, the sign-in plugins only check credentials. Each person's groups and profile come from the catalog `User` with their user name:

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

The catalog provides the `entity` picker of [`picker.v1`](../../kigumi/spec/capabilities/picker.v1/openapi.yml): as a user types, it suggests the entities they may read whose name, title, description, or profile display name or email has every word typed, best first (an exact name, then a name that starts with it, then a title word, then anywhere), and with nothing typed it offers the first ones. Pages use it through the shell's `<kigumi-picker source="catalog/entity">` (the [Pickers guide](../guides/pickers.md) has examples of selectors for it), or by role with `<kigumi-picker name="user">`: core's named pickers `user`, `group` and `serviceaccount` default to it (see [ui-shell](../ui-shell/docs/plugin-pages.md)). A source names the plugin, so renaming the catalog plugin changes it; named pickers follow the rename.

Its parameters are the query-string form of an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors): the singular name of each list field, `kind`, `type`, `lifecycle`, `tier`, `namespace`, `name`, `tag`, `owner`, `system`, `environment` and `within` (refs with their kind, such as `domain:commerce`), each taking comma-separated values of which any may match, and repeated to add more; `label`, `annotation` and `field` as `key=pattern` (`spec.region=eu-*`), repeated for each pair, all of which must match; `relation` as `type:target`, such as `hasMember:me`, repeated for each relation; `problems` (`none` or `no-errors`) and `group-depth` (0 to 5), the selector's `groupDepth`; parameter names are lowercase, as HTML attribute names are, so a page can give each one to `<kigumi-picker>`. Patterns are globs. `owner` and the targets of `relation` accept `me` and `my-groups`, the signed-in user and the groups their User entity belongs to, which the catalog takes from the user's verified identity and never from a parameter. `requires` is not a selector's: it names a permission, such as `workflows.field.use`, that the user must hold on each suggestion, checked as them in one call to `permission.v1` for the page, with the entity as the resource, in full, and no context. A suggestion they do not hold it on is still listed, with `disabled` set to "You may not use this here", and `lookup` says the same of a stored value; if `permission.v1` cannot answer, every suggestion is disabled, "Permissions cannot be checked now", rather than the picker failing. It is a check for the form; whoever takes the value checks it again. A value that is not one permission name is `400 bad_param`. `discover`, `true`, also offers the entities the user may only find (`catalog.entity.discover`), for a field that only names an entity, such as an owner or whom to share with, and whose server takes a ref the user may only find. Such an entity is found only as the list finds it: when the parameters are `kind`, `namespace` and `owner` alone, with nothing typed or what is typed in its name or title; any other parameter never finds it. Its suggestion is what the list's Limited row shows, its ref, its title or name, its kind as `group`, its owner as `detail` (by its title when the user may read the owner, else the name in its ref) and its page as `href`, with `limited: true`; nothing else of it. Rows rank by ref, name and title when those have every word typed, so where such a row falls says nothing of what is hidden; a cursor without `discover` is no cursor with it. `lookup` with it names such a value the same way, disabled "Not offered here" when the parameters would not find it, rather than as missing. `discover` with `requires`, which asks about the entity in full, is `400 bad_param`, as is any value but `true` or `false`. `cursor` asks for the page after a `nextCursor`, and `limit` for 1 to 50. A suggestion has its kind as `group` and as a badge, with its tier and lifecycle, its owner, system, environment and description as `detail` (only what the user may read), the entity's page as `href` and its error count as `problems`. The `lookup` operation names stored values, in order, and answers `missing` alike for an entity that does not exist and one the user may not read. The same selector, and the same ranking and paging, are in `catalog.v1`'s `queryEntities` ([Search and selectors](docs/reference.md#search-and-selectors)).

Its `lookup` names a value the user may read that these parameters leave out as well, disabled "Not offered here", so a kept value keeps its name but is not picked again; one they may not read, or that is not there, is missing.

With `pickerCreateHref` set, the `entity` picker lists it as `createHref`, and the picker offers it as a "Create new" link.

```html
<kigumi-picker source="catalog/entity" kind="User,Group"><input name="owner"></kigumi-picker>
<kigumi-picker source="catalog/entity" kind="group" relation="hasMember:me"><input name="team"></kigumi-picker>
```

## Starred entities

A signed-in user stars an entity with the Star button beside its title on its page (pressed, it reads Starred; again unstars). Their starred entities then come first:

- in the [entity picker](#entity-picker) and every picker that asks `catalog.v1` for them (the workflows plugin's field picker does): with nothing typed the first ten the picker's selector takes, in the catalog's order, under a Starred heading; with text every starred match, before the better matches of the rest. A row is never listed twice;
- on the entity list, under its Starred filter (`?starred=true`), beside the others, which counts them as it counts the rest. It shows only for a user who has starred something they may read.

Stars are per user, kept by this plugin in its data directory (`KIGUMI_DATA_DIR`, which core sets for a managed plugin: `<dataDir>/<plugin>/stars.json`), at most 200 each. Guests and service accounts have none. Starring needs read access to the entity. A star is kept when the entity goes, or the user may no longer read it, and is then left out of every answer, and out of every count and order, as if it were never made; it shows again when the entity and the access are back. The 200 count it, so unstarring is always possible. One replica keeps the stars: several need a shared store. Without a data directory nobody can star. The [Catalog reference](docs/reference.md#stars-api) has the API.

Wherever the catalog's pages show an entity ref, in the Related card and as who created the entity with which Workflow, it is a [`<kigumi-entity-ref>`](../ui-shell/docs/plugin-pages.md#kigumi-entity-ref): pointing at it or tabbing to it shows a card of what the user may read of the entity, the picker's own preview card.

## Permissions

With [permission-rbac](../permission-rbac/README.md) or another permission plugin installed:

| Permission | Allows |
|---|---|
| `catalog.entity.read` | Seeing an entity. Checked per entity, so lists, counts, relations and filters only show what the user may read |
| `catalog.entity.discover` | Finding an entity without reading it: the catalog's list and the entity's page show only that it exists, its title and its owner, marked Limited, so people can find who to ask. Only on the catalog's pages, in the [entity picker](#entity-picker) with `discover=true`, and in `queryEntities` with `discover`, as a Workflow field that says `discover` asks; other plugins and the API otherwise see readable entities only |
| `catalog.problems.read` | Seeing every problem. Without it, a user sees the problems of the entities they may read, on the Problems page and on each entity's page; problems no entity came from, such as a file that cannot be read or a source that is down, need it |

Without a permission plugin, everyone signed in sees everything.

## Metrics

The catalog serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="catalog"` ([operations](../../kigumi/docs/operations.md#metrics)):

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `catalog_search_duration_seconds` | histogram | `op` (`suggest`, `lookup`, `query`) | How long a search takes to answer, its permission checks included: the entity picker's `suggest` and `lookup` (picker.v1) and `queryEntities` (catalog.v1), which other plugins' pickers and the entity list use. Refused requests are not counted |
| `catalog_search_results` | histogram | `op` | How many items a search answers |
| `catalog_picker_lookup_values_total` | counter | `state` (`shown`, `limited`, `not_offered`, `not_usable`, `missing`) | Values the entity picker looked up, as forms show saved ones: `missing` is gone or not the user's to read, as a Workflow field still naming a deleted entity; `not_offered` the picker would not offer there; `not_usable` fails its field's `requires`; `limited` is named as discovery shows it |
| `catalog_entities` | gauge | `kind` | Entities in the catalog now, by kind ref, such as `component` or `policy.rbac.kigumi` |
| `catalog_problems` | gauge | `severity` (`error`, `warning`) | Problems the catalog shows now, its own (a document it cannot load) and its validators' |
| `catalog_complete` | gauge | | 1 once every source and defaults provider has answered (catalog.v1's `complete`), so consumers that act on an entity being absent act |
| `catalog_source_fetches_total` | counter | `source`, `result` (`changed`, `unchanged`, `error`) | Asks of a source for its documents; `unchanged` is a 304 |
| `catalog_source_fetch_duration_seconds` | histogram | `source` | How long a source takes to answer |
| `catalog_source_up` | gauge | `source` | 1 when the source's last answer was good; while 0 the catalog keeps its last good documents |
| `catalog_source_last_success_timestamp_seconds` | gauge | `source` | When the source last answered well, as Unix seconds: how stale its documents can be |
| `catalog_validator_runs_total` | counter | `validator`, `result` (`success`, `error`) | Asks of an entity validator about every entity of its kinds; a validator in error keeps its problems from the catalog |

It serves [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too, such as its calls to core in `http_client_request_duration_seconds`.

## Configuration

| Key | Default | Description |
|---|---|---|
| `refresh` | `10s` | How often to check sources for changes |
| `extraKindSchemas` | `[]` | Schemas of kinds that are not built in, each a group's, such as `[./kigumi-plugins/permission-rbac/schemas]` for `Role`, `RoleBinding` and `Policy` in `rbac.kigumi`: files, or directories of `*.yaml`, `*.yml` and `*.json` files, relative to kigumi's working directory. Their kinds load, their ref fields make relations as a built-in kind's do, and the check operation checks their entities against them. Every kind that is not built in needs one. See [other kinds](../../kigumi/docs/catalog-entities.md#other-kinds) |
| `kindStyles` | `{}` | How kinds of other groups are drawn, by kind ref (`policy.rbac.kigumi`) or group (`rbac.kigumi`), a kind's setting before its group's: `tone`, one of `slate`, `sage`, `clay`, `plum`, `sand` and `pine`, and `icon`, one of [kigumi's icons](../ui-shell/docs/plugin-pages.md#icons). Unset, a group's kinds share the tone the catalog gives the group, and show the icon their schema names (`x-kigumi-icon`): up to six groups each have their own tone, the same on every catalog with the same groups. Two kinds of a group with one icon, or two groups with one tone, set the `KindStyles` condition False on the Status page, naming them; set one apart here. A built-in kind keeps its own colour and icon. See [kind colours and icons](#kind-colours-and-icons) |
| `pickerCreateHref` | unset | Where the [entity picker](#entity-picker)'s "Create new" link goes: a path such as `/catalog/new`, or an http(s) URL, offered after the suggestions when nothing it suggests is what was typed. The catalog has no page that creates entities, so it names yours, such as a [Workflow](../workflows/README.md)'s page; unset, no link |
| `globalNamespaces` | `[]` | Namespaces whose rules apply to the whole catalog, such as `[kigumi-system]`: sent to every [entity-defaults](docs/reference.md#entity-defaults) provider as the one list of global namespaces, and only their rules may fill in who may see or own what: `metadata.access`, and owner, membership, system and environment ref fields such as `spec.owner`, a Group's `spec.parent` and `spec.members`, a User's `spec.memberOf` and a Component's `spec.system` and `spec.environment` (a fill of them from a rule anywhere else is refused with a problem; labels policies read are not guarded, since a team's rule fills only its own namespace). Whoever may write there decides defaults, owners and access for every entity, so give write access to them (repository permissions, CODEOWNERS, RBAC) only to those who run kigumi. `default` is refused: everyone writes entities there |
| `hierarchy.warnDepth` | `32` | How many levels deep an entity may be nested, through `subdomainOf`, `domain`, `subsystemOf`, `system`, `subcomponentOf` and a group's `parent`, before it has a warning on the Problems page, from 1 to 10000. Only a warning: a selector's `within` follows any depth, so a rule never stops applying below some level |
| `entityList.defaults` | `{}` | The entity list's filters when it opens, by filter: `kind`, `type`, `owner`, `lifecycle`, `tag`, `namespace`, `starred` (any value: the user's [starred entities](#starred-entities)). For example `{kind: Component}`. A default that matches nothing the user may read falls back to All |
| `entityPage.empty` | `hide` | Whether a plugin's tab or card that has nothing for the entity shows: `hide` or `show`. Layouts and their entries can set their own. See [Empty tabs and cards](docs/entity-pages.md#empty-tabs-and-cards) |
| `entityPage.layouts` | `[]` | How entity pages arrange tabs and cards. See [Entity pages](docs/entity-pages.md) |
| `entityPage.tones` | `[]` | How entity pages are coloured. See [Entity pages](docs/entity-pages.md#entity-tones) |

## Reference

- [Catalog reference](docs/reference.md): sources, the `catalog.v1` API, permission filtering and problems
- [Entity kinds](docs/kinds.md)
- [Entity files](docs/file-format.md)
- [Entity pages](docs/entity-pages.md)

## Development

```sh
make build
make test
```
