# Entity pages

Choose which tabs and cards an entity page shows, in what order, and in which colours. You set all of it under `entityPage` in the catalog's config.

To add a tab or card from your own plugin, see [Entity page extensions](entity-extensions.md).

## Entity page layout

A layout arranges the pages of the entities its `match` selects:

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

The first layout that selects the entity is used. An entity no layout selects gets the [default page](#the-default-page).

A malformed layout is refused with a message naming the layout and entry, and the config isn't applied. You can have up to 64 layouts.

| Field | Meaning |
|---|---|
| `name` | Its name: lower-case letters, digits and hyphens. |
| `match` | [Which entities](#which-entities-it-is-for) it is for. |
| `extends` | Take every field this layout leaves out, except `match`, from another one. |
| `tabs`, `cards` | What to show, in order. |
| `others` | What to do with tabs and cards you don't list: `append` (the default) or `hide`. |
| `hide` | Tabs and cards never to show. A hidden tab's page is not found. |
| `badges` | The [header's badges](#header-badges), in place of `entityPage.badges`. |
| `cardWidth` | The width of cards you give none, in place of their own. |
| `cardHeight` | `row` (the default) makes cards in a row equally tall. `content` makes each as tall as its content. |
| `empty` | What to do with [empty tabs and cards](#empty-tabs-and-cards). |

- With `append`, unlisted tabs and cards come last, in the default order. A newly installed plugin's then show up on their own.
- A list you give replaces the one from `extends`. It isn't added to it. The layout you extend can extend another.
- A layout never shows more than the person could see without it. A plugin's tab or card is left out if they can't use the plugin, or if it isn't for the entity. So a layout needs no access rules.
- Naming a plugin that isn't installed is not an error.

### Which entities it is for

`match` is an [entity selector](../../../kigumi/docs/catalog-entities/selectors.md). Every field you give must hold.

- **Without `match`,** a layout selects every entity, so put it last.
- **`kinds`** are exact, not patterns. Write a kind that isn't built in with its group, such as `policy.rbac.kigumi`. A kind the catalog doesn't load makes the config invalid.
- **`me` and `my-groups`** are the person looking at the page, so a layout can differ by person.
- **`problems`** counts the entity's problems, whoever looks.

The selector reads the whole entity, even what the person can't see. The exception is a [`filter`](../../guides/expressions.md#selector-filters) in CEL. It reads the entity as the person can see it, and `user` is that person. If permissions can't be checked, the filter selects nothing.

### Tabs and cards you can name

Write `<plugin>/<id>`, or `<plugin>/*` for all of a plugin's in their own order. These are the catalog's own. Overview is always the first tab.

| Tab | Shows | On |
|---|---|---|
| `catalog/instances` | Its instances, by tier | Components and resources that have some |
| `catalog/relations` | The relations graph | Everything |
| `catalog/dependencies` | What it needs, and what needs it | Components, instances, APIs, resources |
| `catalog/contains` | What is inside it | Systems, domains, and components with subcomponents |

| Card | Shows | On |
|---|---|---|
| `catalog/metadata` | Labels, tags, source and history | Everything |
| `catalog/links` | `metadata.links` | Entities with links |
| `catalog/related` | The relations table | Everything |
| `catalog/spec` | The spec | Everything |
| `catalog/repositories` | The repositories it is kept in | Entities that name some |
| `catalog/repository` | Where it is, with copy buttons, and where its credentials are kept | Repositories |
| `catalog/used-by` | Every entity kept in it, with folder and owner | Repositories |
| `catalog/subgroups`, `catalog/members` | Its groups and people, even when empty | Groups |
| `catalog/groups` | The groups it is in | Users and service accounts |
| `catalog/owned` | What the user owns, directly or through a group | Users |

User and group pages show `profile.picture` only when it is an inline image, a `data:image/` URL of at most 32 KiB. Otherwise they show the first letter of the name. Pages load no images from other sites.

### One tab or card

An entry is a name, or a mapping:

```yaml
cards:
  - catalog/links
  - {ref: catalog/metadata, width: large, title: About}
tabs:
  - {ref: catalog/relations, title: Consumers}
```

| Field | For | Meaning |
|---|---|---|
| `ref` | both | The name. |
| `title` | both | Replaces its title, 1 to 40 characters. Not with `<plugin>/*`. |
| `empty` | both | `hide` or `show`, for [empty ones](#empty-tabs-and-cards). |
| `badge` | tabs | A [badge](#tab-badges) beside the title. |
| `width` | cards | `small`, `medium`, `large`, `full` or `fill`. Overrides `cardWidth` and the card's own. |
| `height` | cards | `row` or `content`. Overrides `cardHeight`. |
| `tone` | cards | A coloured edge, to point to it: `info`, `ok`, `warning` or `danger`. |
| `grow` | cards | `true`: [take the columns left](#rows-of-cards) at the end of its row. |

`{heading: Operations}` in `cards` starts a new row under a heading. A heading with no card under it is left out.

### How wide cards are

Cards fill rows from left to right.

| Screen | Columns | `small` | `medium` | `large` | `full` |
|---|---|---|---|---|---|
| Wide, 1100 px and up | 6 | 2 | 3 | 4 | 6 |
| Tablet, 700 px and up | 2 | 1 | 1 | 2 | 2 |
| Phone | 1 | 1 | 1 | 1 | 1 |

`fill` takes what the cards before it leave in the row, or a whole row when it starts one.

Cards have no fixed height. Put something too big for a card in a tab, or in a dialog the card opens.

### Rows of cards

Put cards in a list to give them a row of their own:

```yaml
cards:
  - [catalog/metadata, catalog/links]                       # half and half
  - [{ref: argocd/status, width: small}, argocd/history]    # a third, two thirds
```

- A card with a `width` takes its columns. The others share what is left. `cardWidth` and the cards' own widths don't count here.
- A card that is left out, such as `catalog/links` on an entity without links, gives its share to the cards without a width.
- A card with a width keeps it, unless you set `grow: true`. It then takes the columns left when it ends the row. On an entity without links, this gives Metadata the whole row:

  ```yaml
  - [{ref: catalog/metadata, width: medium, grow: true}, {ref: catalog/links, width: medium}]
  ```

- `grow` works outside a list too, when no card follows or the next one doesn't fit. Tablets and wide screens are worked out apart, since their rows end in different places.
- A row has 1 to 6 cards, which must fit in six columns. On a tablet they wrap two to a row, and a card alone in a row takes all of it.

### The default page

Without a layout, a page is the same as with this one:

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

The cards for groups, users and repositories come before the extensions' cards.

## Empty tabs and cards

A plugin can tell the catalog that a tab or card has nothing for an entity, such as no docs or no runs. The catalog leaves it out, unless you say otherwise:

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

The most specific setting applies: the entry's, then the layout's, then `entityPage.empty`. `extends` passes on a layout's.

- A link to a tab that is left out still opens it.
- The catalog's own tabs and cards follow the rules in the tables above.
- When the plugin fails or takes over a second, its last answer counts for an hour. Without one, its tabs and cards show, so an outage never looks like missing data.

Plugins [declare this](entity-extensions.md#say-when-there-is-nothing-to-show) for each tab and card. Those that don't always show.

## Tab badges

A tab can show a [badge](../../../kigumi/docs/plugins/badges.md) beside its title, such as the number of runs in progress. Plugins set one for their own tabs. Change it in a layout:

```yaml
tabs:
  - {ref: catalog/relations, badge: alerts/firing}   # another plugin's badge on the catalog's tab
  - {ref: deployments/deployments, badge: none}     # the plugin's own, left out
```

- `badge` is `<plugin>/<id>` of an entity badge, or `none`. It works on the catalog's own tabs too.
- Set it on one tab, not on `<plugin>/*`. Cards have no badge.
- A badge no plugin serves shows nothing. Look at a page after you change a layout.

The page asks for badges after it is drawn, and again a second after a live event about the entity. A plugin that fails or takes over a second shows no badge, so badges never hold up the page.

## Header badges

Show badges beside an entity's kind and lifecycle, on every tab. For example its [scorecard](../../scorecards/README.md) level:

```yaml
config:
  entityPage:
    badges: [scorecards/level]
    layouts:
      - name: instances
        match: {kinds: [instance]}
        badges: []                 # none on these
```

- An entry is `<plugin>/<id>` of an entity badge, as for [tabs](#tab-badges). You can have up to 4.
- A layout's `badges` replaces the list. `extends` passes it on.
- A badge with nothing to show for the entity is left out.

## Entity tones

Colour pages by what the entity is, so a production database looks like one at a glance:

```yaml
config:
  entityPage:
    tones:
      - name: production
        match: { tiers: [production] }
        tone: danger
        bar: true
        badge: Production
        icon: cloud
        subject: Environment
        banner: Production environment. Make changes with care.
      - name: development
        match: { tiers: [development, testing] }
        tone: ok
        bar: true
        badge: Development
        icon: cloud
        subject: Environment
      - name: deprecated
        match: { lifecycles: [deprecated] }
        tone: warning
        banner: Deprecated. Do not build anything new on this.
```

The first rule whose `match` selects the entity applies, whatever its layout. `match` works [as in layouts](#which-entities-it-is-for).

| Field | Meaning |
|---|---|
| `tone` | `info`, `ok`, `warning` or `danger`. Colours a line over the header, the current tab, the badge and the banner, on every tab. |
| `bar` | `true` colours the site's top bar instead of the line, so nobody can miss it. |
| `badge` | A badge beside the kind and lifecycle, to say why the page is coloured. Up to 30 characters. |
| `icon` | The badge's icon, such as `cloud` for an environment. One of [kigumi's icons](../../ui-shell/docs/plugin-pages.md#icons). |
| `subject` | What the badge is about, such as `Environment`. The hover text is then "Environment: Production". Up to 24 characters. |
| `banner` | A notice under the title. Up to 200 characters. |

Tones are the UI kit's colours, with light and dark values. A rule can't set a colour of its own.

**Match on `tiers`, not on names or labels.** A rule for `production` then covers `prod-eu`, `prod-jp` and any production environment you add later.

A lifecycle is not an environment. `spec.lifecycle: production` tells where a thing is in its life, and `spec.environment` where it runs. The lifecycle badge is never coloured, so nobody mistakes it for the environment.
