# Entity pages

How entity pages are put together: tabs and cards from other plugins, layouts that arrange them, and tones that colour pages by what an entity is.

## How extensions load

```mermaid
sequenceDiagram
    autonumber
    box rgba(14,165,233,0.08) Client
        participant B as Browser
    end
    box rgba(124,58,237,0.08) Catalog
        participant C as catalog
    end
    box rgba(37,99,235,0.08) kigumi core
        participant K as core
    end
    box rgba(22,163,74,0.08) Extension
        participant X as Extension plugin
    end

    B->>C: open entity page
    C->>K: providers of catalog-entity-ui.v1 (as the user)
    K-->>C: plugins the user may access
    C->>X: extensions (cached)
    X-->>C: tabs and cards, each with a match
    C-->>B: page with the matching tabs and cards
    B->>X: load the extension's module
    Note over B: kit: sandboxed, drawn by the page with its UI kit<br/>frame: sandboxed frame<br/>native: in the page (trusted plugins only)
    B->>X: extension's own API calls, as the user
```

## Entity extensions

Other plugins add tabs and Overview cards to entity pages by providing `catalog-entity-ui.v1` ([contract](https://kigumi.sadman.xyz/kigumi/spec/capabilities/catalog-entity-ui.v1/openapi.yml)); installing such a plugin is all it takes. On each entity page the catalog asks core for the providers the user may access, takes each one's extension list (cached, asked again with `If-None-Match` every 10 s; on failure the last good list stays) and keeps those whose `match` selects the entity. A provider that is down (not ready to core) is not asked: its tabs and cards from the last list it gave stay, each saying in its place, under its heading or tab, "Not available right now. Try again in a moment. If it keeps happening, contact your admins.", so a tab users know, or a link to one, does not quietly go; one the catalog never heard list anything since it started has none. An extension whose module does not load says it could not be loaded, in its place only. A `match` is an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"), which the catalog evaluates for the user looking at the page, so `me` and `my-groups` are that user and their groups. The catalog asks with `Kigumi-Match: not`, so providers know it applies `not`:

- a `tab` is listed after Dependencies and opens its own page with the entity header;
- a `card` is a titled box on the Overview tab, beside other plugins' cards. Its optional `width` (`small`, `medium`, the default, `large`, `full` or `fill`) is how wide it asks to be; a layout can change it.

Each extension's element gets a `kigumi` context before it is added: the entity, `entityRef`, its plugin's name and paths, `fetch` to the plugin's own API as the user, `navigate`, `entityPath`, `dialog.open` (a dialog over the whole page with another of the plugin's elements, which closes it with a result), `keymap.set` (a keyboard shortcut the page listens for, such as `mod+k`; a sandboxed frame runs its own while the focus is in it), `notify` (a short notice), `confirm` (a yes or no question in a dialog the page draws, optionally with one checkbox), `actions.register` (an item in the entity's ⋮ menu), `events.on` (live events from core's event hub about this entity, such as a Workflow engine's run changed, without data: ask the plugin again when one arrives, and keep a slow poll; `events.live` says whether they arrive now), the theme, `timeZone` (the IANA zone the page shows times in: the one the person chose, else the browser's; format times in it, such as with the shell's `time.js`, so a frame shows the same times as the page) and the part of the element in view (`viewport`). Where it runs is the operator's choice per plugin (`isolation` in `kigumi.yml`):

- `kit` (default): sandboxed, and drawn by the page with its own UI kit. The element runs in a hidden frame with no origin of its own (no cookies, no access to the page); the page draws a copy of its light DOM, plain HTML and SVG with kit classes (`k-*`) only, no styles of its own (a `<use>` may draw from its own `#fragment` or the shell's icons, `/_kigumi/ui/icons.svg#i-<name>`), and plays back on the element what the user does to the copy. For extensions that declare `kit: true`; the others run in `frame`. The copy may also hold `<kigumi-picker>` ([the shell's picker](../../ui-shell/docs/plugin-pages.md#in-sandboxed-extensions)): it is the page's own element, so it becomes the real picker here and makes its calls as the user, and the extension never sees the suggestions. The extension puts an `<input>` in it and reads the value from that input's `input` and `change` events (and its `value`); of the picker's own clicks and keys, and of `kigumi:pick` and `kigumi:remove`, nothing reaches it, so an `Enter` that picks does not reach the extension's own `Enter` handler. `<kigumi-entity-ref>` ([an entity ref's preview card](../../ui-shell/docs/plugin-pages.md#kigumi-entity-ref)) is the page's own too: its card shows on the page, from the catalog as the user, and the extension sees nothing of it.
- `frame`: sandboxed in the same way, in a frame shown in its place, for extensions with a document of their own. A tab's frame fills the rest of the window below the entity's header and tabs and is the page's one scrolling box, and its `#fragment` stays the same as the page's; a card's frame takes the height of its content. Dialogs it draws itself stay inside the frame; `dialog.open` shows one over the page. A frame, and the frame of a dialog `dialog.open` shows, can draw `<kigumi-picker>` and `<kigumi-entity-ref>`: they run in the frame, and the page relays their `picker.v1` calls (suggest, lookup and the list of named pickers) as the user, and nothing else of the page's API; it also keeps the picker's recent values. The icon sprite is put inline in the frame, since a frame cannot draw one from another origin.
- `native`: in the page itself, for plugins the operator trusts as much as the catalog.

Each extension is mounted on its own: one that fails or does not start within 20 s shows "Couldn't load this section." (with the extension's title) in its place only. Extensions with a malformed `id`, `title`, `placement`, `module` or `match` (an empty or nested `not` entry, or a kind it never takes as written: one that is not built in without its group, or a built-in one with it), or an `element` not starting with `<plugin>-`, are ignored and logged; at most 16 per plugin. Pages with extensions are served with a Content-Security-Policy that only runs scripts from this site.

The header shows the signed-in user, read from the `X-Kigumi-Identity` token for display only (nothing is decided from it), or `guest`.

## Empty tabs and cards

A plugin can say, for each entity and user, whether one of its tabs or cards has anything to show: docs that document the entity, workflows that start from it, runs it had. It declares `presence` on the extension and answers the `presence` call of `catalog-entity-ui.v1`; the catalog asks it as the user, once per plugin and page, and remembers the answer for 15 s. A plugin that is down is not asked, and one that fails to answer in time stands by its last answer for the entity and user, if it gave one within the hour: its tabs and cards then say it is not available only where it had something to show. Without such an answer they show.

Tabs and cards with nothing for the entity are left out, unless the operator says otherwise:

```yaml
entityPage:
  empty: hide                 # the default; show keeps them, with the plugin's own empty state
  layouts:
    - name: services
      match: {kinds: [component]}
      empty: show             # for the tabs and cards of this layout
      tabs:
        - {ref: workflows/workflows, empty: show}   # for this one
```

The most specific setting given applies: the entry's, the layout's (which `extends` passes on), then `entityPage.empty`. The catalog only asks about tabs and cards it would hide: not those set to `show`, the tab being shown, or cards on pages other than Overview, so with `empty: show` a plugin is never asked. A plugin that does not answer within a second, or fails, has its tabs and cards shown, so an outage never looks like an entity without data. A link to a tab left out still opens it. Tabs and cards without `presence`, and the catalog's own, always show.

## Tab badges

A tab can show a [badge.v1](../../../kigumi/docs/plugin-development.md#badges) badge beside its title, about the entity: a count, such as runs in progress, or a short word, such as `failed`, in its tone. An extension tab shows its plugin's own entity badge when it declares `badge: <id>` (catalog-entity-ui.v1). A layout entry's `badge` puts another there, from any plugin that serves badges and on the catalog's own tabs too, or none:

```yaml
tabs:
  - {ref: catalog/relations, badge: alerts/firing}   # another plugin's badge on the catalog's tab
  - {ref: deployments/deployments, badge: none}     # the plugin's own, left out
```

`badge` is `plugin/id` of an entity badge, or `none`; it names one tab, not `plugin/*`, and cards have none. The page asks each provider once, after it is drawn, as the user, and again a second after a live event about the entity and after a relist; a provider that fails, takes over a second, or has nothing to show for the entity shows no badge, so a badge never holds up the page. A `plugin/id` no plugin serves shows nothing, so check it on a page after changing a layout.

## Entity page layout

`entityPage.layouts` sets, per kind of entity, which tabs and Overview cards an entity page shows, in which order, at which width and under which title.

Without a layout for the entity, the page is the default one, the same as this layout:

```yaml
- name: default
  tabs:                                      # after Overview, which is always first
    - catalog/instances                      # components and resources with instances, by tier
    - catalog/relations
    - catalog/dependencies                   # components, instances, APIs and resources
    - catalog/contains                       # systems, domains and components with subcomponents
    # then the extensions' tabs, in kigumi.yml plugin order, each plugin's in its own order
  cards:
    - { ref: catalog/metadata, width: medium }
    - { ref: catalog/links, width: medium }  # entities with links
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

- The first layout whose `match` selects the entity is used. A `match` is an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"): every field given must hold, and `kinds` are exact kind refs, not globs: a kind the catalog does not load, or one that is not built in written without its group, makes the config invalid, as it would select nothing. `me` and `my-groups` are the user looking at the page, so a layout can differ by user; `problems` counts the problems the catalog has with the entity, whoever sees the page.

  The entity is matched as the catalog has it, not as the user may read it, except by a `filter` (CEL, see [Selector filters](../../guides/expressions.md#selector-filters)), which reads it as the user may see it, with what they may not read left out, and `user` as the user looking. If that view cannot be had, because permissions cannot be asked, the filter selects nothing. A layout without `match` selects every entity, so it goes last. An entity no layout selects gets the default page.
- `extends: <layout>` takes every field the layout leaves out, but `match`, from that layout (which may extend another). A list given replaces the other layout's, it is not added to it.
- Tabs and cards are named `<plugin>/<id>`, or `<plugin>/*` for all of a plugin's, in their own order. The catalog's own are the tabs `catalog/instances`, `catalog/relations`, `catalog/dependencies` and `catalog/contains` and the cards `catalog/metadata`, `catalog/links` (the entity's `metadata.links`, left out when it has none), `catalog/related` (the relations table), `catalog/spec` and, on groups only, `catalog/subgroups` and `catalog/members`, which show on every group, empty or not, and, on users only, `catalog/groups` and `catalog/owned`: what the user owns, directly or through the groups they are a member of. On a Repository, `catalog/repository` (where it is, with copy buttons, and where its credentials are kept) and `catalog/used-by` (every entity kept in it, with its folder and owner); on an entity that names repositories in `spec.repositories`, `catalog/repositories` (left out when it names none). These cards and the header of user and group pages show a `profile.picture` that is an inline image (a `data:image/` URL of at most 32 KiB) and the first letter of the name otherwise, in a circle for a person and a rounded square for a group: pages load no images from other sites. Overview is always the first tab.
- An entry is a name or `{ref, width, height, tone, title, grow}`. `width` (cards only) is `small`, `medium`, `large`, `full` or `fill`; it overrides the layout's `cardWidth` and the card's own. `height` (cards only) overrides the layout's `cardHeight` for the card. `tone` (cards only) gives the card a coloured edge, to point to it. `title` (1 to 40 characters) replaces the tab's or card's. `grow: true` (cards only) keeps the card's width while other cards follow it in its row, and gives it the columns left when it ends the row: when the cards after it are left out, the next one does not fit beside it, or none follows. So `[{ref: catalog/metadata, width: medium, grow: true}, {ref: catalog/links, width: medium}]` is half and half, and Metadata alone across the row on an entity without links. Tablets and wide screens are worked out apart, as their rows end in different places.
- A list in `cards` is a row: its cards share a row of their own, and the next card starts a new one. A card given a width takes its columns and the others share what is left, so `[a, b]` is half and half and `[{ref: a, width: small}, b]` a third and two thirds; the card's own width and `cardWidth` do not apply. A card left out of the page (`catalog/links` on an entity without links, or one hidden as empty) leaves its share to the cards without a width, so `[catalog/metadata, catalog/links]` gives Metadata the whole row when there are no links. A card with a width keeps it, unless it grows. A row has 1 to 6 cards, which must fit in a wide screen's six columns. On a tablet a row's cards wrap two to a row, and a card alone in a row takes all of it.
- `{heading: ...}` in `cards` starts a new row under a heading; a heading with no card under it is left out.
- `others` is what happens to tabs and cards the layout does not list: `append` (the default) shows them after the listed ones, in the default order, so a newly installed plugin's appear; `hide` shows only the listed ones.
- `hide` lists tabs and cards never to show. A hidden tab's page is not found.
- `cardWidth`: the width of the cards the layout gives none, in place of their own.
- `cardHeight`: `row` (the default) makes the cards in a row as tall as the tallest, `content` each as tall as its own content.
- A layout never shows what the user could not see otherwise: the tabs and cards of a plugin the user may not access, that is down or whose `match` does not select the entity are left out wherever the layout puts them. So a layout needs no access rules of its own, and naming a plugin that is not installed is not an error.

Cards have no fixed height. Something too big for a card belongs in a tab, or in a dialog the card opens. A malformed layout keeps the config from being applied, with a message naming the layout and entry.

## Entity tones

`entityPage.tones` colours entity pages by what the entity is, whatever layout arranges them, so that a production database or a deprecated API reads as such at a glance. The first rule whose `match` (as for layouts) selects the entity applies:

```yaml
config:
  entityPage:
    tones:
      - name: production
        match: { tiers: [production] }
        tone: danger
        bar: true
        badge: "env: production"
        banner: Production environment. Make changes with care.
      - name: development
        match: { tiers: [development, testing] }
        tone: ok
        bar: true
        badge: "env: development"
      - name: deprecated
        match: { lifecycles: [deprecated] }
        tone: warning
        banner: Deprecated. Do not build anything new on this.
```

- `tone` (`info`, `ok`, `warning` or `danger`) colours a line over the entity's header, the current tab, the badge and the banner, on every tab of the entity. Tones are kit.css colours (`--k-info`, `--k-ok`, `--k-warning`, `--k-danger`) with their light and dark values; a rule cannot set a colour of its own.
- `bar: true` paints the site's top bar in the tone instead of the line, so that it cannot be missed: production against dev, say. Without it the top bar keeps its colour.
- `badge` (up to 30 characters of plain text) is a badge in the tone beside the entity's kind and lifecycle, to say why the page is coloured: `env: production`, say. The lifecycle badge itself is never coloured, so that it is not taken for the environment.
- `banner` (up to 200 characters of plain text) is a notice under the entity's title, in the tone.

Environments are not lifecycles: `spec.lifecycle` says where a thing is in its life (`experimental`, `production`, `deprecated`), and `spec.environment` where it runs. Match on `tiers`, not on environment names or labels: a rule for `production` colours `prod-eu`, `prod-jp` and whatever production environment is declared next, with nothing to keep in step.
