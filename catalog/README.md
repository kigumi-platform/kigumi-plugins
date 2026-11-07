# catalog

Software catalog for [kigumi](https://kigumi.sadman.xyz/kigumi). It merges the YAML documents of every catalog source (plugins providing `catalog-source.v1`, such as `catalog-source-fs` for a directory and `catalog-source-git` for a git repository) into one catalog, provides the `catalog.v1` capability (components, APIs, resources, systems, domains, groups and users) and serves a small read-only web UI at its mount, `/catalog`.

Pages use the kigumi shell when `ui-shell` is installed.

Sources only fetch YAML; this plugin validates it, expands refs, computes relations over all sources together (so an entity in one source can own, depend on or belong to one in another), enforces permissions and serves the API and UI. Backstage-style `catalog-info.yaml` files work unchanged.

## File format

Each document a source returns is one entity. A file may hold several YAML documents separated by `---`; empty documents are skipped.

Accepted `apiVersion`: `kigumi/v1`, `backstage.io/v1alpha1`, `backstage.io/v1beta1`. Kinds: `Component`, `API`, `Resource`, `System`, `Domain`, `Group`, `User`, `Workflow` (case-insensitive in the file, canonical in the output). [docs/kinds.md](docs/kinds.md) describes each kind, its spec fields and the usual `type` and `lifecycle` values, with an example.

```yaml
apiVersion: backstage.io/v1alpha1
kind: Component
metadata:
  name: payments
  title: Payments
  description: Card payments service
  labels: {tier: gold}
  tags: [go]
spec:
  type: service
  lifecycle: production
  owner: team-a            # short form of group:default/team-a
  system: shop
  dependsOn: [ledger, resource:default/postgres]
  providesApis: [payments-api]
---
apiVersion: kigumi/v1
kind: Group
metadata:
  name: team-a
spec:
  type: team
  profile: {displayName: Team A}
  parent: engineering
---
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

`metadata.name` is required and must match `^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`. A name with capital letters is lowercased and reported as a problem. `metadata.namespace` defaults to `default`.

### Entity refs

Refs are `kind:namespace/name` with a lowercase kind, for example `user:default/alice`. In YAML you may write short forms, where the field implies the kind: `name`, `namespace/name` or `kind:name`. The API always returns full refs.

| Field | Implied kind |
|---|---|
| `owner` | group |
| `system` | system |
| `domain` | domain |
| `dependsOn` | component |
| `providesApis`, `consumesApis` | api |
| `memberOf` | group |
| `members` | user |
| `parent` | group |

`owner` applies to Component, API, Resource, System, Domain and Workflow; `system` to Component, API and Resource; `domain` to System; `dependsOn` to Component and Resource; `providesApis` and `consumesApis` to Component; `memberOf` to User; `members` and `parent` to Group.

### Relations

Relations are computed from the spec fields, in both directions, and listed on each entity as `{type, targetRef}` sorted by type then target.

| Spec field | Relation | Inverse |
|---|---|---|
| `owner` | `ownedBy` | `ownerOf` |
| `system`, `System.domain` | `partOf` | `hasPart` |
| `dependsOn` | `dependsOn` | `dependencyOf` |
| `providesApis` | `providesApi` | `apiProvidedBy` |
| `consumesApis` | `consumesApi` | `apiConsumedBy` |
| `User.memberOf`, `Group.members` | `memberOf` / `hasMember` | the other one |
| `Group.parent` | `childOf` | `parentOf` |

Declaring a membership on both the user and the group gives one relation each way, not two.

## Configuration

Set in `kigumi.yml` under the plugin's `config`. Sources are not configured here: the catalog reads every plugin that provides `catalog-source.v1`, in `kigumi.yml` order.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `refresh` | string (Go duration) | `10s` | How often to poll the sources. Minimum `1s`. |
| `extraKinds` | array of kind names | `[]` | Extra kinds to load, each matching `^[A-Z][A-Za-z0-9]*$` (for example `Role`, `RoleBinding`, `Policy`). They are served like any other entity but get no kind-specific validation and no relations. Their refs use the lowercased kind (`rolebinding:kigumi-system/dev-editors`), and the `kind` filter is case-insensitive. |
| `entityPage.layouts` | array | `[]` | How entity pages arrange their tabs and Overview cards; see [Entity page layout](#entity-page-layout). |
| `entityPage.tones` | array | `[]` | How entity pages are coloured; see [Entity tones](#entity-tones). |

```yaml
apiVersion: kigumi/v1

plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    config:
      refresh: 10s
  - name: catalog-source-fs
    run: ./kigumi-plugins/catalog-source-fs/bin/catalog-source-fs
    config:
      root: /srv/catalog
  - name: catalog-source-git
    run: ./kigumi-plugins/catalog-source-git/bin/catalog-source-git
    config:
      url: https://git.example.com/platform/catalog.git
```

## Sources

On start and every `refresh` the plugin asks core for the providers of `catalog-source.v1` (`GET /_kigumi/providers/catalog-source.v1`) and calls each one's `documents` operation through core (`GET /_kigumi/cap/catalog-source.v1@<plugin>/documents`), as itself, with `If-None-Match` set to the `ETag` of its last answer. Sources are polled in parallel, each with a 30 second timeout.

- A changed answer replaces that source's documents. After any change the whole index is rebuilt from every source's current documents and swapped in at once, so readers never see a half-loaded catalog. An unchanged source (`304`) costs nothing.
- A source that fails (an error status such as `503 source_unavailable`, a timeout, a malformed answer) keeps its last good documents and adds the problem `source <plugin> unavailable: <reason>` until it answers again.
- A source that is no longer listed is dropped with its entities. If the list itself cannot be fetched, the sources already known keep being polled and a `cannot list catalog sources` problem is shown.
- The plugin is healthy (`200`) once the sources are listed and each has answered once, successfully or with an error turned into a problem, so the first page is not half empty. Until its first poll the API answers `503 not_configured`.

Each entity remembers where it came from, shown as `Source` on its page: `<plugin>:<location>` and the line, for example `catalog-source-git:services/payments.yaml:12`.

## Using it for sign-in

With a catalog installed, profile and group membership can come from `User` and `Group` entities while the auth plugin only handles credentials. In `kigumi.yml`:

```yaml
auth:
  users: catalog

plugins:
  - name: auth-basic
    run: ./kigumi-plugins/auth-basic/bin/auth-basic
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
  - name: catalog-source-fs
    run: ./kigumi-plugins/catalog-source-fs/bin/catalog-source-fs
    config:
      root: /srv/catalog
```

Core resolves the user that `auth-basic` returns (for example `alice`, which is `user:default/alice`) against the catalog. Add a `User` entity named after the login and list its groups in `memberOf`.

## API (`catalog.v1`)

Served under `/_kigumi/cap/catalog.v1/`; core calls it for other plugins and browsers.

- `GET entities?kind=&namespace=&owner=&type=&lifecycle=&tag=&label=k=v&annotation=k=v&email=&q=&limit=&offset=` returns `{"items": [...], "total": n}`. Filters combine with AND. `kind` is case-insensitive. `owner` takes a full or short group ref; an owner the caller may not read matches nothing. `type` and `lifecycle` match `spec.type` and `spec.lifecycle` exactly but case-insensitively; `tag` is one of `metadata.tags`, exactly. `label` can repeat. `email=<address>` matches `spec.profile.email` case-insensitively (User and Group entities). `annotation=<key>=<value>` matches `metadata.annotations` exactly, splitting on the first `=` after the key; it can repeat, and a value without `=` gives `400 bad_filter`. Core can use these two to find a person's `User` entity by email or by an annotation such as `github.com/user-login`. `q` matches name, title and description, case-insensitively. `limit` defaults to 100 and is at most 1000; a bad `limit`, `offset`, `owner` or `label` gives `400`. Items are sorted by kind, namespace, name.
- `GET entities/{kind}/{namespace}/{name}` returns the entity, or `404 entity_not_found`.
- `GET problems` returns `{"items": [{"source", "line", "message"}]}`.

Errors look like `{"error": {"code": "...", "message": "..."}}`.

## Permissions

The plugin lists `permission.v1` under `optional` in its manifest and needs `KIGUMI_CORE` (set by core) to use it. For every UI request, and every API call that carries `X-Kigumi-Identity`, it asks the permission provider through core (`POST /_kigumi/cap/permission.v1/authorize`, forwarding the identity unchanged):

- `catalog.entity.read` on resource type `catalog-entity`, ref = the entity ref, attributes = the full entity JSON, one check per entity, in chunks of 1000. The entities list hides unreadable entities, and `total` and paging (`offset`, `limit`) apply to the readable matches. A single entity that is not readable is `404 entity_not_found`, the same as a missing one. The UI list, filter options and counts, and detail pages follow the same rule. For a get with an identity, a ref that does not exist is also put to the provider (one `catalog.entity.read` check on the ref, without attributes, answer ignored), so a provider outage gives `503` for missing and existing refs alike instead of revealing which exist.
- Relations never reveal unreadable entities: in the same batch the plugin also checks `catalog.entity.read` on every relation target that exists in the catalog (attributes = that target's full entity), and leaves out relations to targets the user may not read, in API responses and as rows or links in the UI. The ref fields of the spec (the ones in the table under Relations) are redacted the same way: an unreadable `owner`, `system`, `domain` or `parent` is dropped from the spec, and list fields such as `dependsOn` lose those items, so an unreadable entity is never named. Targets that are not in the catalog stay listed. Other spec fields are returned as written.
- `catalog.problems.read` (no resource) for the problems endpoint and page (`403` when denied). The entity list shows the problems badge only when it is allowed.

`metadata.access` is kept as written and served in the API (and sent in the attributes above), so a permission provider can grant read access from the entity itself; see the permission-rbac README. It is visible to everyone who can read the entity.

A list request checks every matching entity and every relation target of those, not only the requested page, in sequential batches of 1000 checks (each up to 2 seconds). That is fine for a homelab-sized catalog; very large catalogs with a slow provider will list slowly.

A change to the permission provider's policies applies after the provider's own `pollInterval` (default 10 s); policies kept in this catalog also wait for this plugin's `refresh` (and the source's own interval, for catalog-source-git). Core also caches `plugin.access` answers for 10 s, so that permission lags by up to about 20 s with the defaults. Entity reads here are not cached.

Capability calls without `X-Kigumi-Identity` are system calls (core resolving users, permission-rbac reading policies) and are never filtered.

If no plugin provides `permission.v1` (core answers `404 capability_not_found`) nothing is filtered; the plugin remembers this for 10 seconds (a provider may be installed later) and for no longer than the next config push, which asks again. The same applies when `KIGUMI_CORE` is empty, with one warning at startup. Any other failure (core errors, a timeout of 2 seconds, a malformed answer) fails closed: `503 permission_unavailable` from the API and a 503 page in the UI. Entities are never shown when a check cannot be completed.

## UI

Server-rendered HTML (the ui-shell plugin, when present, adds the frame and the copy buttons). Its only script loads other plugins' entity extensions (below). Links are built from `X-Forwarded-Prefix` (fallback `/catalog`). Pages send a `Content-Security-Policy` that allows scripts from the site only, with no inline scripts or event handlers.

- `/catalog/` lists entities, 50 a page (`?page=2`; Previous and Next links keep the filters and search). A filter panel beside the table (a collapsed "Filters" block above it on narrow screens) narrows the list by kind, type, owner, lifecycle, tag and, when entities span more than one namespace, namespace (`?kind=Component&type=service&owner=group:default/dev&lifecycle=production&tag=java&namespace=default`, matched like the API's filters; an owner that is not a valid ref matches nothing). Each dropdown counts the readable entities per value, within the chosen kind (Kind counts all readable entities), and offers only owners the user may read; a dropdown with no values is left out. With the ui-shell a change applies at once (`data-k-autosubmit`); without JavaScript an Apply button submits them (it is hidden in a `<noscript>` when scripts run). The box above the table searches (`?q=`) within the filters; "Clear filters" keeps the search.
- `/catalog/<kind>/<namespace>/<name>` shows an entity: its kind and lifecycle as badges, then cards with its metadata, relations as links and spec as YAML, arranged as its [layout](#entity-page-layout) says. Tabs lead to its relations graph and dependencies. The `⋮` menu by the title views the source, downloads it or copies the entity ref.
- `/catalog/<kind>/<namespace>/<name>/relations` draws the entity and its neighbours as a graph, one relation deep or two with `?depth=2`: what it points at to its right, what points at it to its left, in the forward form of each relation (`ownedBy` for an `ownedBy`/`ownerOf` pair). Each node shows its kind's icon and colour (Component blue, API violet, Resource orange, System green, Domain cyan, Group pink, User amber, any other kind grey) and its `spec.type`; edges from one entity that share a relation share one label. Zoom with the − + Fit buttons or Ctrl and the wheel, pan by dragging. Pointing at a node lights up what it touches, with its relations to other neighbours dashed; clicking it shows its details with links to open it or explore from it, and the legend's kinds filter the graph (`?hide=Resource,User`), which closes up around what is left: a filtered entity goes, with whatever is reached only through it, and exploring from a node keeps the filter. Refs that are not in the catalog show dashed; past 40 entities the rest are counted, not drawn.
- `/catalog/<kind>/<namespace>/<name>/dependencies` lists what the entity depends on, what depends on it, and the APIs it provides and consumes (or, for an API, its providers and consumers), with kind, type, lifecycle and owner. Components, APIs and resources have it.
- `/catalog/<kind>/<namespace>/<name>/contains` lists the parts of a system (its components, APIs and resources) or domain (its systems), in the same table.
- `/catalog/<kind>/<namespace>/<name>/source` shows the whole entity as the API returns it (relations included, redacted like the API), as YAML or with `?format=json` as JSON. Add `raw=1` for the bare document (`application/yaml` or `application/json`).
- `/catalog/<kind>/<namespace>/<name>/-/<plugin>/<id>` is a tab another plugin adds (below).
- `/catalog/problems` lists problems. When there are any and the user may read them, the entity list shows their count as a badge by its title, linking here.

### Entity extensions

Other plugins add tabs and Overview cards to entity pages by providing `catalog-entity-ui.v1` ([contract](https://kigumi.sadman.xyz/kigumi/spec/capabilities/catalog-entity-ui.v1/openapi.yml)); installing such a plugin is all it takes. On each entity page the catalog asks core for the providers the user may access, takes each one's extension list (cached, asked again with `If-None-Match` every 10 s; on failure the last good list stays) and keeps those whose `match` selects the entity:

- a `tab` is listed after Dependencies and opens its own page with the entity header;
- a `card` is a titled box on the Overview tab, beside other plugins' cards. Its optional `width` (`small`, `medium`, the default, `large`, `full` or `fill`) is how wide it asks to be; a layout can change it.

Each extension's element gets a `kigumi` context before it is added: the entity, `entityRef`, its plugin's name and paths, `fetch` to the plugin's own API as the user, `navigate`, `entityPath`, `dialog.open` (a dialog over the whole page with another of the plugin's elements, which closes it with a result), `keymap.set` (a keyboard shortcut the page listens for, such as `mod+k`), `notify` (a short notice), `confirm` (a yes or no question in a dialog the page draws, optionally with one checkbox), `actions.register` (an item in the entity's ⋮ menu), the theme and the part of the element in view (`viewport`). Where it runs is the operator's choice per plugin (`isolation` in `kigumi.yml`):

- `kit` (default): sandboxed, and drawn by the page with its own UI kit. The element runs in a hidden frame with no origin of its own (no cookies, no access to the page); the page draws a copy of its light DOM, plain HTML and SVG with kit classes (`k-*`) only, no styles of its own, and plays back on the element what the user does to the copy. For extensions that declare `kit: true`; the others run in `frame`.
- `frame`: sandboxed in the same way, in a frame shown in its place, for extensions with a document of their own. A tab's frame fills the rest of the window below the entity's header and tabs and is the page's one scrolling box, and its `#fragment` stays the same as the page's; a card's frame takes the height of its content. Dialogs it draws itself stay inside the frame; `dialog.open` shows one over the page.
- `native`: in the page itself, for plugins the operator trusts as much as the catalog.

Each extension is mounted on its own: one that fails or does not start within 20 s shows "This extension could not be loaded." in its place only. Extensions with a malformed `id`, `title`, `placement` or `module`, or an `element` not starting with `<plugin>-`, are ignored and logged; at most 16 per plugin. Pages with extensions are served with a Content-Security-Policy that only runs scripts from this site.

The header shows the signed-in user, read from the `X-Kigumi-Identity` token for display only (nothing is decided from it), or `guest`.

### Entity page layout

`entityPage.layouts` sets, per kind of entity, which tabs and Overview cards an entity page shows, in which order, at which width and under which title.

Without a layout for the entity, the page is the default one, the same as this layout:

```yaml
- name: default
  tabs:                                      # after Overview, which is always first
    - catalog/relations
    - catalog/dependencies                   # components, APIs and resources
    - catalog/contains                       # systems and domains
    # then the extensions' tabs, in kigumi.yml plugin order, each plugin's in its own order
  cards:
    - { ref: catalog/metadata, width: medium }
    # then the extensions' cards, in the same order, at the width each asks for (medium if none)
    - { ref: catalog/related, width: full }   # the relations table
    - { ref: catalog/spec, width: full }
  cardHeight: row                            # cards in a row as tall as the tallest
```

Cards fill rows left to right in that order. A wide screen (1100 px and up) has six columns: `small` takes two, `medium` three, `large` four and `full` all six. A tablet (700 px and up) has two columns: `small` and `medium` take one, `large` and `full` both. A phone has one column. `fill` takes what the cards before it in its row leave, or the whole row when it starts one.

An example:

```yaml
config:
  entityPage:
    layouts:
      - name: payments-apis
        extends: apis                # everything but match from apis, then...
        match: { kinds: [api], owners: [team-payments] }
        cards:                       # ...its own cards instead
          - { ref: pagerduty/oncall, width: small }
          - catalog-api-docs/summary
      - name: apis
        match: { kinds: [api] }
        tabs:
          - catalog-api-docs/definition
          - { ref: catalog/relations, title: Consumers }
        cards:
          - catalog/metadata
          - catalog-api-docs/summary
          - { heading: Operations }
          - { ref: argocd/*, width: full }
      - name: services
        match: { kinds: [component], types: [service], lifecycles: [production] }
        cardHeight: content
        cards:
          - [{ ref: argocd/status, width: large }, { ref: catalog/metadata, height: row }]
          - [{ ref: pagerduty/oncall, tone: warning }, argocd/history]
        others: hide
      - name: default
        hide: [catalog/spec]
```

- The first layout whose `match` selects the entity is used. Every field given must hold, and a field holds when any of its values does:
  - `kinds` (any case), `types` (`spec.type`), `lifecycles` (`spec.lifecycle`, any case), `namespaces`, `tags`;
  - `owners` and `systems`: entity refs, with the kind `group` or `system` and the namespace `default` when left out (`team-a`, `user:alice`, `ops/platform`), held by the entity's `ownedBy` or `partOf` relation;
  - `labels` and `annotations`: `{key: value}`, `"*"` for any value.

  Every value may use `*` for any run of characters, matched against the whole value: `namespaces: ["*-prod"]` matches every team's prod namespace such as `payments-prod`, but not `payments-prod-eu`, and `owners: ["payments-*"]` every `payments-` group. A field the entity does not have matches nothing, not even `*`.

  The entity is matched as the catalog has it, not as the user may read it, so every user gets the same layout. A layout without `match` selects every entity, so it goes last. An entity no layout selects gets the default page.
- `extends: <layout>` takes every field the layout leaves out, but `match`, from that layout (which may extend another). A list given replaces the other layout's, it is not added to it.
- Tabs and cards are named `<plugin>/<id>`, or `<plugin>/*` for all of a plugin's, in their own order. The catalog's own are the tabs `catalog/relations`, `catalog/dependencies` and `catalog/contains` and the cards `catalog/metadata`, `catalog/related` (the relations table), `catalog/spec` and, on groups only, `catalog/subgroups` and `catalog/members`, which show on every group, empty or not, and, on users only, `catalog/groups` and `catalog/owned`: what the user owns, directly or through the groups they are a member of. These cards and the header of user and group pages show a `profile.picture` that is an inline image (a `data:image/` URL of at most 32 KiB) and the first letter of the name otherwise, in a circle for a person and a rounded square for a group: pages load no images from other sites. Overview is always the first tab.
- An entry is a name or `{ref, width, height, tone, title}`. `width` (cards only) is `small`, `medium`, `large`, `full` or `fill`; it overrides the layout's `cardWidth` and the card's own. `height` (cards only) overrides the layout's `cardHeight` for the card. `tone` (cards only) gives the card a coloured edge, to point to it. `title` (1 to 40 characters) replaces the tab's or card's.
- A list in `cards` is a row: its cards share a row of their own, and the next card starts a new one. A card given a width takes its columns and the others share what is left, so `[a, b]` is half and half and `[{ref: a, width: small}, b]` a third and two thirds; the card's own width and `cardWidth` do not apply. A row has 1 to 6 cards, which must fit in a wide screen's six columns. On a tablet a row's cards wrap two to a row, and a card alone in a row takes all of it.
- `{heading: ...}` in `cards` starts a new row under a heading; a heading with no card under it is left out.
- `others` is what happens to tabs and cards the layout does not list: `append` (the default) shows them after the listed ones, in the default order, so a newly installed plugin's appear; `hide` shows only the listed ones.
- `hide` lists tabs and cards never to show. A hidden tab's page is not found.
- `cardWidth`: the width of the cards the layout gives none, in place of their own.
- `cardHeight`: `row` (the default) makes the cards in a row as tall as the tallest, `content` each as tall as its own content.
- A layout never shows what the user could not see otherwise: the tabs and cards of a plugin the user may not access, that is down or whose `match` does not select the entity are left out wherever the layout puts them. So one layout serves every user, and naming a plugin that is not installed is not an error.

Cards have no fixed height. Something too big for a card belongs in a tab, or in a dialog the card opens. A malformed layout keeps the config from being applied, with a message naming the layout and entry.

### Entity tones

`entityPage.tones` colours entity pages by what the entity is, whatever layout arranges them, so that a production database or a deprecated API reads as such at a glance. The first rule whose `match` (as for layouts) selects the entity applies:

```yaml
config:
  entityPage:
    tones:
      - name: prod
        match: { labels: { env: prod } }
        tone: danger
        bar: true
        badge: "env: prod"
        banner: Production environment. Make changes with care.
      - name: dev
        match: { labels: { env: dev } }
        tone: ok
        bar: true
        badge: "env: dev"
      - name: deprecated
        match: { lifecycles: [deprecated] }
        tone: warning
        banner: Deprecated. Do not build anything new on this.
```

- `tone` (`info`, `ok`, `warning` or `danger`) colours a line over the entity's header, the current tab, the badge and the banner, on every tab of the entity. Tones are kit.css colours (`--k-info`, `--k-ok`, `--k-warning`, `--k-danger`) with their light and dark values; a rule cannot set a colour of its own.
- `bar: true` paints the site's top bar in the tone instead of the line, so that it cannot be missed: production against dev, say. Without it the top bar keeps its colour.
- `badge` (up to 30 characters of plain text) is a badge in the tone beside the entity's kind and lifecycle, to say why the page is coloured: `env: prod`, say. The lifecycle badge itself is never coloured, so that it is not taken for the environment.
- `banner` (up to 200 characters of plain text) is a notice under the entity's title, in the tone.

Environments are not lifecycles: `spec.lifecycle` says where a thing is in its life (`experimental`, `production`, `deprecated`), so mark the environment with a label (`env: prod`) and match on that.

## Problems

Bad input never stops the plugin; it is reported at `/catalog/problems` and by the `problems` operation, each with a `source`, the `line` where the YAML document starts (`0` if unknown) and a message. `source` is `<plugin>:<location>` for a document, the plugin name for a source that is unavailable, and empty for a problem of the catalog itself. Reported: what a source could not read (invalid YAML, unreadable files, a failed git fetch), unavailable sources, a document that is not a mapping, missing or unsupported `apiVersion`, missing or unknown `kind`, missing or invalid `metadata.name` and `namespace`, malformed refs, duplicate entities (the first in source order, then location order, wins; the problem names both places) and refs to entities that do not exist (the relation is still listed).

## Build and test

```sh
make build   # bin/catalog
make test    # go vet and go test
```

Dependencies: Go standard library and `gopkg.in/yaml.v3`. A test loads `../catalog-source-fs/examples/catalog`, the example catalog the demo serves.
