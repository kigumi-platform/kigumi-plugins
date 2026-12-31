# Entity page extensions

Add a tab, a card or a menu item to the catalog's entity pages from your own plugin. People see it as soon as the plugin is installed.

## Add one

Provide `catalog-entity-ui.v1` ([contract](../../../kigumi/spec/capabilities/catalog-entity-ui.v1/openapi.yml)), and list your extensions:

```http
GET /_kigumi/cap/catalog-entity-ui.v1/extensions
```

```json
{"items": [{
  "id": "status", "title": "Rollout", "placement": "card", "width": "small",
  "module": "/assets/status.js", "element": "argocd-status",
  "match": {"kinds": ["component"]}, "kit": true
}]}
```

- **`placement: tab`** adds a tab after the catalog's own. It opens a page with the entity's header.
- **`placement: card`** adds a titled box to the Overview. `width` is how wide it asks to be. A [layout](entity-pages.md#entity-page-layout) can change it.
- **`placement: menu`** adds an item to the entity's **⋮** menu that opens your element in a dialog. Use it for something people do now and then. `icon` is one of the [shell's icons](../../ui-shell/docs/plugin-pages.md#icons). `dialog` has its `size`, and `form: true` when people enter something in it.
- **`match`** is an [entity selector](../../../kigumi/docs/catalog-entities/selectors.md) for the entities it is on. `me` and `my-groups` are the person looking. A kind that isn't built in needs its group.
- **`element`** is a custom element that `module` defines. Its name starts with `<plugin>-`.

A plugin can have 16. One with a malformed field is ignored and logged.

The catalog sends `Kigumi-Match: not` to show that it applies `not` in a `match`. It keeps your list and asks again every 10 seconds, with `If-None-Match`. If that fails, the last good list stays.

## What your element gets

The catalog sets a `kigumi` property on the element before adding it to the page. Use only that to reach kigumi, never `fetch` or cookies of your own. The code then works in every isolation mode.

| Property | For |
|---|---|
| `entity`, `entityRef` | The entity. |
| `plugin`, `basePath`, `apiBase`, `catalogPath` | Names and paths. |
| `fetch` | Your plugin's own API, as the person. |
| `navigate`, `entityPath` | Going to other pages. |
| `dialog.open` | A dialog over the whole page, with another of your elements. It closes with a result. Set `form: true` when people enter something in it, so a click beside it doesn't close it. |
| `confirm` | A yes or no question, optionally with one checkbox. |
| `notify` | A short notice. |
| `keymap.set` | A keyboard shortcut, such as `mod+k`. In a sandbox it also works while the focus is in your frame. |
| `actions.register` | An item in the entity's menu. |
| `events.on`, `events.live` | [Live events](#live-events) about the entity. |
| `theme`, `timeZone` | Light or dark, and the zone the page shows times in. |
| `viewport` | The part of your element in view. |

The [contract](../../../kigumi/spec/capabilities/catalog-entity-ui.v1/openapi.yml) has their arguments and limits.

Format times in `timeZone`, for example with the shell's [`time.js`](../../ui-shell/docs/plugin-pages.md#times). It is the zone the person chose, or else the browser's.

### Live events

`events.on` calls you when something changes about the entity, such as a run. The event carries no data, so ask your plugin again. Keep a slow poll as well, in case one is lost. `events.live` tells whether events arrive now.

## Isolation

The operator chooses where your element runs, with `isolation` on your plugin in `kigumi.yml`:

| Mode | Where it runs |
|---|---|
| `kit` (the default) | In a hidden sandbox. The page draws a copy with its own UI kit. |
| `frame` | In a sandboxed frame in its place. |
| `native` | In the page itself. Only for plugins trusted as much as the catalog. |

A sandbox has no origin of its own: no cookies, and no access to the page.

### `kit`

Declare `kit: true` if your element renders plain HTML and SVG with the kit's classes (`k-*`). Without it, your extension runs in `frame`.

- Use no styles of your own.
- A `<use>` can draw from its own `#fragment`, or from the shell's icons at `/_kigumi/ui/icons.svg#i-<name>`.
- What the person does to the copy, the page plays back on your element.

### `frame`

Use it when you bring a document of your own, such as an API explorer.

- **A tab's frame** fills the window below the entity's header, and is the page's only scrolling box. Its `#fragment` stays the same as the page's.
- **A card's frame** is as tall as its content.
- **Dialogs** you draw stay inside the frame. `dialog.open` shows one over the page. It is as tall as its content. It keeps its height while people filter a list in it, and fits again when they fold a `<details>`.
- **Icons** are put inline in the frame, since a frame can't draw them from another origin.

### Pickers and entity refs in a sandbox

[`<kigumi-picker>`](../../guides/pickers.md#in-sandboxed-extensions) and [`<kigumi-entity-ref>`](../../ui-shell/docs/plugin-pages.md#kigumi-entity-ref) work in every mode. They make their calls as the person.

**In `kit`,** they are the page's own elements:

- Put an `<input>` in the picker. Read the value from that input, and from its `input` and `change` events.
- You never see the suggestions, or what a ref's card shows.
- The picker's own clicks and keys, `kigumi:pick` and `kigumi:remove` don't reach you. So an `Enter` that picks doesn't trigger your own `Enter` handler.

**In `frame`,** they run in your frame, or in the frame of a dialog. The page relays only their `picker.v1` calls: suggest, lookup and the list of named pickers. It also keeps the picker's recent values.

## Say when there is nothing to show

Set `presence: true` on an extension that is sometimes empty, or a menu item that not everyone can use, and answer:

```http
GET /_kigumi/cap/catalog-entity-ui.v1/presence?entity=component:default/payments
```

```json
{"items": {"docs": {"present": false}}}
```

The operator chooses whether [empty tabs and cards](entity-pages.md#empty-tabs-and-cards) show. By default they don't.

- Answer within a second, for the person in `X-Kigumi-Identity`. The catalog remembers your answer for 15 seconds.
- You are asked once for each page, and only about what the catalog would hide. It doesn't ask about the tab being shown, about cards on pages other than the Overview, or with `empty: show`.
- If you fail or are down, your last answer for that entity and person counts for an hour. After that your tabs and cards show.

## Show a badge on your tab

Set `badge: <id>` on a tab to show one of your [entity badges](../../../kigumi/docs/plugins/badges.md) beside its title. The operator can [choose another](entity-pages.md#tab-badges).

## When something fails

Each extension is mounted on its own, so a failure shows only in its place.

| What happens | What people see |
|---|---|
| Your plugin is down | Your tabs and cards stay, with a notice to try again shortly. Links to them still work. |
| It has been down since the catalog started | Nothing. The catalog doesn't have your list yet. |
| The module doesn't load, or doesn't start within 20 seconds | "Couldn't load" and your title. |

## How it works

```mermaid
sequenceDiagram
    autonumber
    box rgba(14,165,233,0.1)
        participant B as Browser
    end
    box rgba(124,58,237,0.1)
        participant C as catalog
    end
    box rgba(59,130,246,0.1)
        participant K as core
    end
    box rgba(22,163,74,0.1)
        participant X as Extension
    end

    B->>C: open entity page
    C->>K: who extends<br/>entity pages?
    K-->>C: plugins this<br/>user may use
    C->>X: extensions (cached)
    X-->>C: tabs and cards, each with a match
    C-->>B: the matching<br/>tabs and cards
    B->>X: load the extension's module
    Note over B,C: kit: drawn by the page<br/>frame: sandboxed frame<br/>native: in the page
    B->>X: its own API calls, as the user
```

Pages with extensions have a Content-Security-Policy that runs scripts from this site only.

The header shows who is signed in, or `guest`. That is only for display: nothing is decided from it.
