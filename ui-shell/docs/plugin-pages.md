# Building plugin pages

How a plugin page uses the shell: the markup and styles of `kit.css`, the `<kigumi-shell>` element's API, how navigation stays fast, the icons and the files the shell serves.

## Using it in a plugin page

Add the three tags to any page. Keep `blocking="render"` on the script: the browser then waits for the shell before the first paint, so the top bar and sidebar are there when the page (or a view transition into it) is shown:

```html
<link rel="stylesheet" href="/_kigumi/ui/kit.css">
<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>
<kigumi-shell>
  ...the plugin's page...
</kigumi-shell>
```

Plain HTML (headings, tables, form controls, buttons, `code`, `pre`, `dl`, images no wider than their box) is styled by `kit.css` with no classes. Forms do not stack by default: add `.k-form` to stack full-width fields, or `.k-toolbar` to lay controls out inline. Extra classes: `.k-card`, `.k-grid`, `.k-badge`, `button.secondary`, `button.danger` (for what destroys or cannot be undone), `.k-banner` (a notice about the page), `.k-muted`, `.k-form`, `.k-toolbar`, `.k-error`, `.k-title` (heading with actions on the right), `.k-tabs` (links as tabs; mark the current one `aria-current="page"`), `.k-split` (a side column, such as a list of pages, beside the main one, kept in view as the page scrolls: `<div class="k-split"><nav>…</nav><div>…</div></div>`; a third child is a column on the right, such as what is on the page, left out below 1100 px), `.k-nav` (links down the side in nested lists; mark the current one `aria-current="page"`; a section without a page is a `<details>` with its title as the `<summary>`) and `.k-menu` (a `<details>` dropdown: `<details class="k-menu"><summary aria-label="More">…</summary><div>links or buttons</div></details>`; the shell closes it on an outside click or Escape), `.k-actions` (on a table's last `th` and `td`: a row's actions, such as its `.k-menu`, at the row's end and only as wide as they are). A button with `data-k-copy="<id>"` copies that element's text, shows a toast and, for two seconds, a tick and "Copied" in place of its own content. A `<form data-k-autosubmit>` submits itself (`requestSubmit()`) when one of its `<select>`s changes; keep a submit button in it for pages seen without JavaScript. Code is highlighted with a span per token in one of the editor-like groups `.k-hl-keyword`, `-string`, `-number`, `-comment`, `-function`, `-type`, `-constant`, `-tag`, `-attribute`, `-variable`, `-inserted`, `-deleted` and `-heading`, coloured by the matching `--k-hl-*` variables in both themes. Text is set in Inter and code in JetBrains Mono, both bundled. Tones colour a thing by what it means: `.k-tone-info`, `.k-tone-ok`, `.k-tone-warning` or `.k-tone-danger` sets `--k-tone`, which `.k-badge` and `.k-banner` take (`<span class="k-badge k-tone-danger">deprecated</span>`). Colours are CSS variables (`--k-bg`, `--k-fg`, `--k-muted`, `--k-line`, `--k-soft`, `--k-primary`, `--k-primary-fg`, `--k-danger`, `--k-ok`, `--k-warning`, `--k-info`; `--k-secondary`, `--k-secondary-fg`, `--k-header-bg` and `--k-header-fg` only when configured, so use them with a fallback). Light and dark follow the system, or `<html data-theme="light|dark">`.

## JavaScript API

`<kigumi-shell>` draws the top bar (title, light/dark toggle, user menu or Sign in link), the sidebar from `/_kigumi/nav` (a drawer below 768 px) and puts the page in its content area. With the `bare` attribute it shows only the title and theme toggle and centres the page in a card, without fetching the navigation; use it for a login page. There, `class="k-signin"` spaces the content, `data-k-title` on an element fills in the title, and a hidden `<a data-k-logins>` shows, linking to the chooser, when `/_kigumi/me` lists more than one way to sign in. With `tone="info|ok|warning|danger"` the top bar takes that tone's colour, strong and the same in both themes, with white text, so a page tells at a glance where one is (an entity in production, say).

On the element:

| Member | Description |
|---|---|
| `user` | Promise of the signed-in user `{sub, name?, email?, groups, guest}`, or `null` (no user, `bare`, or `/_kigumi/me` failed) |
| `nav` | Promise of the nav items `[{label, icon, order, path}]` in core's order, or `[]` on failure or with `bare` |
| `notify(message, level)` | Shows a toast; `level` is `info` (default), `ok`, `warning` or `error` (or `danger`); hidden after 5 s |
| `confirm({title, message, confirm, tone, checkbox})` | Asks in a modal dialog; resolves `true` when the user agrees, `false` for Cancel or Escape. `confirm` labels the agreeing button (default `OK`); `tone: "danger"` styles it as destructive and focuses Cancel; `checkbox: {label, checked}` asks one option with the question, and the answer is then `{confirmed, checked}` (as the catalog's extension `confirm`; an older shell answers a boolean, the box left unticked). Feature-detect it (`shell.confirm ? … : confirm(…)`) on older shells |
| `theme` | `"system"`, `"light"` or `"dark"`; settable, stored in `localStorage` key `kigumi.theme` and applied as `<html data-theme>` |

`shell.js` also defines `<kigumi-picker>`, which suggests values as one types in the `<input>` it wraps, from a [`picker.v1`](../../../kigumi/spec/capabilities/picker.v1/openapi.yml) picker, named one of two ways:

- `name` asks for a named picker, such as `user` or `group`, which `kigumi.yml` maps to a picker and its parameters (`pickers`, served at `GET /_kigumi/pickers`; `user` and `group` default to the catalog's entity picker). The operator decides what answers, so use a name for a role many pages share. The element takes no parameters then: the name may point at another plugin, whose parameters differ.
- `source` names the picker as `<plugin>/<id>`, and the element's other attributes are its parameters (comma-separated for several values). Use it for a field of its own, such as production services of one team. Renaming the plugin changes the source.

Set one, not both; an unknown name gives no suggestions. Suggestions are only what the user may see, as the providing plugin decides; with the plugin access check on, the user must also be allowed that plugin. Picking one puts its value in the input, fires `input` (with `detail.kigumiPick: true`) and `change` on it, as typing would, so form code that listens to the input sees it, then fires `kigumi:pick` with `{value, label, description?}` on the element; `Enter` then picks instead of submitting the form. `limit` sets how many to show (default 8). The input stays an ordinary field: a value can be typed, and without the picker it gets no suggestions. The value is only a suggestion the user chose: check it again where it is used.

```html
<kigumi-picker name="user"><input name="approver" placeholder="Find a user"></kigumi-picker>
<kigumi-picker source="catalog/entity" kind="User,Group"><input name="owner" placeholder="Find an owner"></kigumi-picker>
<kigumi-picker source="catalog/entity" kind="Component" owner="group:default/team-a" type="service"><input name="service"></kigumi-picker>
```

Any plugin can add pickers by providing `picker.v1`, such as `github/repos` for a plugin named `github`.

`user` and `nav` exist as soon as the element is defined:

```html
<script type="module">
  await customElements.whenDefined("kigumi-shell");
  const shell = document.querySelector("kigumi-shell");
  const user = await shell.user;
  shell.notify(user ? `Hello, ${user.name ?? user.sub}` : "Not signed in", "ok");
</script>
```

On screens 768 px and wider, the sidebar button at the left of the top bar collapses the sidebar to a rail of icons, with each label as a tooltip, and expands it again. The choice is kept in `localStorage` key `kigumi.nav` and applied as `<html data-k-nav="rail">` before the page draws. On narrower screens that button is replaced by the menu button, which opens the sidebar as a drawer with full labels.

The theme button switches between light and dark: its icon shows the theme in effect (sun or moon), whether chosen or taken from the system setting, and follows the system live while nothing is chosen. A click stores the opposite theme. While a choice is stored, the user menu offers "Match system theme", which clears it. In `bare` mode the toggle works the same, without the reset item.

The top bar reads `/_kigumi/me`: `user`, `login` (where to sign in: the chooser below when there are several ways, else the one login page) and `logout` (the sign-out path of the provider that signed this user in). Signed-in users get a user menu with Your profile, a link to `profile` when it is set, Signed-in devices, a link to `sessions` (the shell's `<mount>/sessions` page, set when core keeps sessions), and Sign out, a `POST` to `logout`; guests see "Guest" and a Sign in link to `login` with `?next=` set to the current page, and no Sign out. When `/_kigumi/nav` answers `401` and `login` is set, the shell redirects there with `?next=` set to the current page. When `/_kigumi/me` or `/_kigumi/nav` is unavailable, the shell shows a banner and the page itself still works.

Plugins add icons to the top bar with `ui.header` in their manifest; `/_kigumi/me` lists those the user may see as `header`, and the shell draws them for signed-in users, left of the user menu, in the order of the `header` config key when it is set. An item is a link to its page, unless its `panel` names a capability the shell knows. Today that is `inbox.v1`: the item becomes a bell with a badge of unread notifications (polled each minute while the tab is visible) and a dropdown of the latest, each with when, who sent it and the group it came through (its `reason`), to open (marking it read), mark read or dismiss, plus Mark all read and a link to the whole inbox. When `inbox.v1` answers `404` or `403` the bell is the plain link. After the bell changes the inbox it fires `kigumi:inbox-changed` on `document` with `detail.source` `"shell"`; a page that changes the inbox fires the same event with its own source, and the bell reloads for any source but `"shell"`.

## Events

The events kigumi's pages fire for plugin code, all as `CustomEvent`s with their data in `detail`. A test in ui-shell fails when a page fires a `kigumi:` event this table does not have.

| Event | Fired on | When | `detail` | Bubbles |
|---|---|---|---|---|
| `kigumi:pick` | `<kigumi-picker>` | A suggestion is picked, after `input` and `change` on its `<input>` | `{value, label, description?}` | yes |
| `kigumi:inbox-changed` | `document` | The inbox changed: the shell's bell fires it, and so does any page that changes the inbox, such as the notifications page; reload unless `source` is your own | `{source}`, who changed it, such as `"shell"` or `"notifications"` | no |
| `kigumi:theme` | An entity tab's or card's element ([`catalog-entity-ui.v1`](../../../kigumi/spec/capabilities/catalog-entity-ui.v1/openapi.yml)) | The page's theme changed | `{theme}`, `light` or `dark` | no |
| `kigumi:viewport` | An entity tab's or card's element ([`catalog-entity-ui.v1`](../../../kigumi/spec/capabilities/catalog-entity-ui.v1/openapi.yml)) | The part of the element in view changed | `{viewport: {top, height}}` | no |

The catalog's sandbox frame and the page that holds it also pass `kigumi:ready` and `kigumi:init` between them as `postMessage`s: they are its own, and no plugin sends or receives them.

## Navigation

Every link is a normal full page load; the shell only makes it look smooth:

- **Chrome from cache.** The last `/_kigumi/me` and `/_kigumi/nav` answers are kept in `sessionStorage` under `kigumi.shell.v1` as `{me, nav}` (the user's name, email, groups, the login paths (`logins`, `login`), the logout path and the nav items; per tab, gone when the tab closes). On the next page the top bar and sidebar are drawn from it at once, then redrawn only if the fresh answers differ. The cache is cleared on Sign out, on any `bare` page (the login page), when a fresh `me` shows another user or no user, and when `me` or `nav` answers `401`. `user` and `nav` on the element always resolve to the fresh answers. The banner shows only when there is nothing usable: a fresh request failed and the cache has no valid copy.
- **No layout shift.** Until `shell.js` defines the element, `kit.css` reserves the top bar, sidebar and content padding (`kigumi-shell:not(:defined)`, with a `bare` variant), using the `--k-shell-bar`, `--k-shell-side` and `--k-shell-max` tokens the chrome also uses.
- **View transitions.** `kit.css` opts into cross-document view transitions (`@view-transition`), unless the user prefers reduced motion. The content cross-fades for 150 ms; the top bar and the desktop sidebar (exposed as `::part(header)` and `::part(nav)`) keep their place. Browsers without support navigate as before.
- **Hover prefetch.** Outside `bare` mode the shell adds Speculation Rules that prefetch same-origin links on hover (`eagerness: "moderate"`), except `/_kigumi`, `/api` and every auth provider's mount (the first segment of each `logins[].href` and of `logout`), each with everything below it, and the `login` page itself. Only the exact `login` path is skipped, since it may be the chooser under the shell's own mount (`/home/login`), and `/home` must stay prefetchable. Skipped where the browser does not support them or when `/_kigumi/me` could not be read. Prefetching issues ordinary `GET` requests for pages the user may never open, so plugin pages must not change state on `GET`.

## Icons

<!-- icons: made by go test -update from web/icons.svg -->
Icons a plugin may name (`spec.Icons` in kigumi's spec module), for `ui.nav.icon` and an auth plugin's `icon`. On a nav item an unknown name shows the label's first letter; an auth plugin rejects it.

| Icon | Name | Icon | Name | Icon | Name |
|---|---|---|---|---|---|
| ![home](icons/home.svg) | `home` | ![list](icons/list.svg) | `list` | ![shield](icons/shield.svg) | `shield` |
| ![users](icons/users.svg) | `users` | ![user](icons/user.svg) | `user` | ![settings](icons/settings.svg) | `settings` |
| ![box](icons/box.svg) | `box` | ![book](icons/book.svg) | `book` | ![code](icons/code.svg) | `code` |
| ![database](icons/database.svg) | `database` | ![git-branch](icons/git-branch.svg) | `git-branch` | ![rocket](icons/rocket.svg) | `rocket` |
| ![chart](icons/chart.svg) | `chart` | ![key](icons/key.svg) | `key` | ![lock](icons/lock.svg) | `lock` |
| ![search](icons/search.svg) | `search` | ![server](icons/server.svg) | `server` | ![cloud](icons/cloud.svg) | `cloud` |
| ![file](icons/file.svg) | `file` | ![layers](icons/layers.svg) | `layers` | ![bell](icons/bell.svg) | `bell` |
| ![calendar](icons/calendar.svg) | `calendar` | | | | |

Pages may also use these, which are not nav icons, as `<svg><use href="/_kigumi/ui/icons.svg#i-more"/></svg>`:

| Icon | Name | For |
|---|---|---|
| ![more](icons/more.svg) | `more` | More actions, a menu |
| ![braces](icons/braces.svg) | `braces` | Code or data, such as JSON |
| ![copy](icons/copy.svg) | `copy` | Copy to the clipboard |
| ![check](icons/check.svg) | `check` | Done, or copied |
| ![download](icons/download.svg) | `download` | Download |
| ![link](icons/link.svg) | `link` | A link |
| ![external](icons/external.svg) | `external` | Opens outside, in a new tab |
| ![edit](icons/edit.svg) | `edit` | Edit |

The icons are [Lucide](https://lucide.dev)'s, under the ISC licence ([LICENSE-icons](../web/LICENSE-icons)).
<!-- /icons -->

## Served files

`GET|HEAD /_kigumi/cap/ui.v1/{kit.css,shell.js,icons.svg,inter.woff2,jetbrains-mono.woff2}`, plus `logo`, `logo-dark` and `favicon` when configured (with the type found in the file), each with a strong `ETag`; a matching `If-None-Match` gives `304`. The fonts are sent with `Cache-Control: public, max-age=604800`, the rest with `no-cache`. A page whose CSP sets `default-src` needs `font-src 'self'`.
